package remote

import (
	"errors"
	"io/fs"
	"net/textproto"
	"strconv"
	"strings"
	"time"

	"github.com/rasalas/hoist/internal/ftp"
)

// listMethod is the command a connection uses to list a directory including dotfiles.
type listMethod int

const (
	methodUnknown listMethod = iota
	methodMLSD
	methodListA // LIST -a
	methodList  // plain LIST; dotfiles may be missing
)

func (m listMethod) String() string {
	return [...]string{"undecided", "MLSD", "LIST -a", "LIST"}[m]
}

func (m listMethod) cmd() string {
	return [...]string{"", "MLSD", "LIST -a", "LIST"}[m]
}

// lister picks the listing command per connection. Servers differ: MLSD may
// be missing or hide dotfiles (pure-ftpd), LIST hides them unless -a is given,
// and some servers read "-a" as a file name (ProFTPD, when such a file exists).
// It keeps probing until a directory with a dotfile settles the question.
type lister struct {
	mlsd   bool // FEAT advertised MLST
	method listMethod
	aOK    bool // LIST -a was seen to work
	aBad   bool // LIST -a was seen to be read as a path
}

// list lists the current directory. run executes one command and returns
// all entries, "." and ".." included.
func (l *lister) list(run func(cmd string) ([]Entry, error)) ([]Entry, error) {
	if l.method != methodUnknown {
		es, err := run(l.method.cmd())
		return visible(es), err
	}
	if l.mlsd {
		m, err := run("MLSD")
		switch {
		case notImplemented(err):
			l.mlsd = false
		case err != nil:
			return nil, err
		case hasDotfile(m):
			l.method = methodMLSD
			return visible(m), nil
		case l.aBad:
			l.method = methodMLSD
			return visible(m), nil
		default:
			a, ok, err := l.probeA(run, visible(m))
			if err != nil {
				return nil, err
			}
			if !ok {
				l.method = methodMLSD
				return visible(m), nil
			}
			if hasDotfile(a) {
				// MLSD hid what LIST -a shows.
				l.method = methodListA
				return visible(a), nil
			}
			return visible(m), nil // no dotfiles here; decide later
		}
	}
	if l.aBad {
		l.method = methodList
		es, err := run("LIST")
		return visible(es), err
	}
	a, ok, err := l.probeA(run, nil)
	if err != nil {
		return nil, err
	}
	if !ok {
		l.method = methodList
		return a, nil // probeA returned the plain listing
	}
	if l.aOK {
		l.method = methodListA
	}
	return visible(a), nil
}

// probeA runs LIST -a and reports whether the server honored the flag. ref is
// a listing known to be complete apart from dotfiles (MLSD), or nil. When the
// flag was not honored, the result is the plain LIST output instead.
func (l *lister) probeA(run func(cmd string) ([]Entry, error), ref []Entry) ([]Entry, bool, error) {
	a, err := run("LIST -a")
	if err != nil && !refused(err) {
		return nil, false, err
	}
	if err == nil && hasDotDirs(a) {
		l.aOK = true // "." and ".." only show up when -a was understood
		return a, true, nil
	}
	if err == nil && ref != nil && !suspicious(visible(a), ref) {
		return a, true, nil
	}
	plain, perr := run("LIST")
	if perr != nil {
		if err != nil {
			return nil, false, err
		}
		return nil, false, perr
	}
	plain = visible(plain)
	if err != nil || suspicious(visible(a), plain) {
		l.aBad = true
		return plain, false, nil
	}
	if len(visible(a)) > 0 {
		l.aOK = true
	}
	return a, true, nil
}

// suspicious reports whether a LIST -a result looks like "-a" was read as a
// path: nothing, or just a file named -a, while the directory has more.
func suspicious(a, ref []Entry) bool {
	if len(ref) == 0 {
		return false
	}
	if len(a) == 0 {
		return true
	}
	return len(a) == 1 && a[0].Name == "-a" && (len(ref) > 1 || ref[0].Name != "-a")
}

func visible(es []Entry) []Entry {
	out := es[:0:0]
	for _, e := range es {
		if e.Name != "." && e.Name != ".." && e.Name != "" {
			out = append(out, e)
		}
	}
	return out
}

func hasDotfile(es []Entry) bool {
	for _, e := range es {
		if strings.HasPrefix(e.Name, ".") && e.Name != "." && e.Name != ".." {
			return true
		}
	}
	return false
}

func hasDotDirs(es []Entry) bool {
	for _, e := range es {
		if e.Name == "." || e.Name == ".." {
			return true
		}
	}
	return false
}

func notImplemented(err error) bool {
	var te *textproto.Error
	return errors.As(err, &te) && (te.Code == 500 || te.Code == 501 || te.Code == 502 || te.Code == 504)
}

// refused is a reply rejecting the command itself, not a lost connection or data channel.
func refused(err error) bool {
	var te *textproto.Error
	if !errors.As(err, &te) {
		return false
	}
	return te.Code >= 450 && te.Code != 421 && te.Code != 425 && te.Code != 426
}

// parseListing turns raw MLSD or LIST lines into entries. Lines that do not
// parse (e.g. "total 12") are skipped.
// LIST times are taken as UTC, like the client library does.
func parseListing(cmd string, lines []string, now time.Time) []Entry {
	var out []Entry
	for _, line := range lines {
		var (
			e   *ftp.Entry
			err error
		)
		if cmd == "MLSD" {
			e, err = ftp.ParseMLSDLine(line, time.UTC)
		} else {
			e, err = ftp.ParseListLine(line, now, time.UTC)
		}
		if err != nil {
			continue
		}
		out = append(out, Entry{
			Name:    e.Name,
			Size:    int64(e.Size),
			ModTime: e.Time,
			IsDir:   e.Type == ftp.EntryTypeFolder,
			IsLink:  e.Type == ftp.EntryTypeLink,
			Mode:    lineMode(cmd, line),
		})
	}
	return out
}

// lineMode reads permissions from an "ls -l" style line or an MLSD UNIX.mode fact.
func lineMode(cmd, line string) fs.FileMode {
	if cmd == "MLSD" {
		facts, _, _ := strings.Cut(line, " ")
		for _, f := range strings.Split(facts, ";") {
			k, v, ok := strings.Cut(f, "=")
			if ok && strings.EqualFold(k, "unix.mode") {
				if n, err := strconv.ParseUint(v, 8, 32); err == nil {
					return fs.FileMode(n) & fs.ModePerm
				}
			}
		}
		return 0
	}
	if len(line) < 10 || !strings.ContainsRune("-dl", rune(line[0])) {
		return 0
	}
	var m fs.FileMode
	for i, c := range line[1:10] {
		if c != '-' && c != 'S' && c != 'T' {
			m |= 1 << (8 - i)
		}
	}
	return m
}
