package demo

import (
	"archive/tar"
	"bufio"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/rasalas/hoist/internal/remote"
)

// The commands the releases strategy, docroot and the task runner send
// (internal/deploy, internal/task). Nothing here runs a program: each one is
// simulated on the server folder, like remotetest.Shell does in memory.
var (
	cpRE      = regexp.MustCompile(`^cp -a( --reflink=auto)? (\S+) (\S+)$`)
	extractRE = regexp.MustCompile(`^mkdir -p (\S+) && tar -xzf - -C (\S+)$`)
)

func (s *Server) Exec(ctx context.Context, cmd string, o remote.ExecOptions) (int, error) {
	if err := s.pace.op(ctx); err != nil {
		return -1, err
	}
	out, errw := o.Stdout, o.Stderr
	if out == nil {
		out = io.Discard
	}
	if errw == nil {
		errw = io.Discard
	}
	dir := clean(o.Dir)
	switch {
	case strings.HasPrefix(cmd, "command -v sha256sum"):
		io.WriteString(out, "sha256sum\nshasum\ntar\nreflink\n")
		return 0, nil
	case cmd == "sha256sum -c --quiet" || cmd == "shasum -a 256 -c --quiet":
		return s.checkSums(dir, o.Stdin, out), nil
	case cpRE.MatchString(cmd):
		m := cpRE.FindStringSubmatch(cmd)
		return s.copyTree(unquote(m[2]), unquote(m[3]), errw), nil
	case cmd == `find . \( -type f -o -type l \) -print0`:
		return s.find(dir, out), nil
	case cmd == "xargs -0 rm -rf --":
		b, _ := io.ReadAll(o.Stdin)
		for _, p := range strings.Split(string(b), "\x00") {
			if p != "" {
				s.removeAll(path.Join(dir, p))
			}
		}
		return 0, nil
	case extractRE.MatchString(cmd):
		m := extractRE.FindStringSubmatch(cmd)
		return s.extract(ctx, unquote(m[2]), o.Stdin, errw), nil
	case strings.HasPrefix(cmd, "rm -rf -- "):
		for _, p := range words(strings.TrimPrefix(cmd, "rm -rf -- ")) {
			s.removeAll(p)
		}
		return 0, nil
	case cmd == "sh -s":
		return s.script(ctx, o.Stdin, out)
	}
	fmt.Fprintf(errw, "demo server: %s: not simulated\n", firstWord(cmd))
	return 127, nil
}

func firstWord(cmd string) string {
	if w := words(cmd); len(w) > 0 {
		return w[0]
	}
	return cmd
}

func unquote(w string) string {
	if ws := words(w); len(ws) == 1 {
		return ws[0]
	}
	return w
}

// words splits a POSIX shell line into words, understanding single quotes.
func words(line string) []string {
	var out []string
	var cur strings.Builder
	in, started := false, false
	for i := 0; i < len(line); i++ {
		c := line[i]
		switch {
		case in && c == '\'':
			in = false
		case in:
			cur.WriteByte(c)
		case c == '\'':
			in, started = true, true
		case c == '\\' && i+1 < len(line):
			i++
			cur.WriteByte(line[i])
			started = true
		case c == ' ' || c == '\t':
			if started {
				out = append(out, cur.String())
				cur.Reset()
				started = false
			}
		default:
			cur.WriteByte(c)
			started = true
		}
	}
	if started {
		out = append(out, cur.String())
	}
	return out
}

func (s *Server) checkSums(dir string, in io.Reader, out io.Writer) int {
	failed := 0
	sc := bufio.NewScanner(in)
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	for sc.Scan() {
		sum, p, ok := strings.Cut(sc.Text(), "  ")
		if !ok {
			continue
		}
		b, err := os.ReadFile(s.disk(s.real(path.Join(dir, p), true)))
		switch {
		case err != nil:
			fmt.Fprintf(out, "%s: FAILED open or read\n", p)
			failed++
		case hexSum(b) != sum:
			fmt.Fprintf(out, "%s: FAILED\n", p)
			failed++
		}
	}
	if failed > 0 {
		return 1
	}
	return 0
}

func hexSum(b []byte) string {
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

// copyTree copies a folder with its files, links and folders (cp -a).
func (s *Server) copyTree(from, to string, errw io.Writer) int {
	err := s.editLinks(func(l map[string]string) (bool, error) {
		from, to := resolve(l, from, true), resolve(l, to, false)
		if !s.isDir(from) {
			return false, fmt.Errorf("cp: %s: No such file or directory", from)
		}
		if _, err := os.Lstat(s.disk(to)); err == nil {
			return false, fmt.Errorf("cp: %s exists", to)
		}
		src, dst := s.disk(from), s.disk(to)
		err := filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			rel, _ := filepath.Rel(src, p)
			target := filepath.Join(dst, rel)
			info, err := d.Info()
			if err != nil {
				return err
			}
			if d.IsDir() {
				return os.MkdirAll(target, 0o755)
			}
			b, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			if err := os.WriteFile(target, b, 0o644); err != nil {
				return err
			}
			return os.Chtimes(target, info.ModTime(), info.ModTime())
		})
		if err != nil {
			return false, err
		}
		changed := false
		for p, t := range l {
			if strings.HasPrefix(p, from+"/") {
				l[to+p[len(from):]] = t
				changed = true
			}
		}
		return changed, nil
	})
	if err != nil {
		fmt.Fprintln(errw, err)
		return 1
	}
	return 0
}

// find lists the files and links below dir as ./path, NUL-separated.
func (s *Server) find(dir string, out io.Writer) int {
	links := s.readLinks()
	real := resolve(links, dir, true)
	base := s.disk(real)
	var found []string
	_ = filepath.WalkDir(base, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		rel, _ := filepath.Rel(base, p)
		found = append(found, "./"+filepath.ToSlash(rel))
		return nil
	})
	for l := range links {
		if strings.HasPrefix(l, real+"/") {
			found = append(found, "./"+l[len(real)+1:])
		}
	}
	sort.Strings(found)
	for _, p := range found {
		io.WriteString(out, p+"\x00")
	}
	return 0
}

// removeAll removes p with everything below it; a link is removed, not followed.
func (s *Server) removeAll(p string) {
	_ = s.editLinks(func(l map[string]string) (bool, error) {
		real := resolve(l, p, false)
		if real == "/" {
			return false, nil
		}
		if _, ok := l[real]; ok {
			delete(l, real)
			return true, nil
		}
		changed := false
		for q := range l {
			if strings.HasPrefix(q, real+"/") {
				delete(l, q)
				changed = true
			}
		}
		os.RemoveAll(s.disk(real))
		return changed, nil
	})
}

func (s *Server) extract(ctx context.Context, dir string, in io.Reader, errw io.Writer) int {
	gz, err := gzip.NewReader(in)
	if err != nil {
		fmt.Fprintln(errw, "tar:", err)
		return 2
	}
	tr := tar.NewReader(gz)
	base := s.real(dir, true)
	if err := os.MkdirAll(s.disk(base), 0o755); err != nil {
		fmt.Fprintln(errw, "tar:", err)
		return 2
	}
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return 0
		}
		if err != nil {
			fmt.Fprintln(errw, "tar:", err)
			return 2
		}
		p := s.disk(path.Join(base, clean(h.Name)))
		switch h.Typeflag {
		case tar.TypeDir:
			os.MkdirAll(p, 0o755)
		case tar.TypeReg:
			b, err := io.ReadAll(tr)
			if err == nil {
				err = s.pace.transfer(ctx, len(b))
			}
			if err == nil {
				err = os.MkdirAll(filepath.Dir(p), 0o755)
			}
			if err == nil {
				err = os.WriteFile(p, b, 0o644)
			}
			if err != nil {
				fmt.Fprintln(errw, "tar:", err)
				return 2
			}
		}
	}
}

// script answers a task script (task.Script): its exports, cd and command.
func (s *Server) script(ctx context.Context, in io.Reader, out io.Writer) (int, error) {
	b, _ := io.ReadAll(in)
	var cmd, dir string
	for _, l := range strings.Split(string(b), "\n") {
		switch {
		case strings.HasPrefix(l, "cd "):
			if w := words(strings.TrimSuffix(strings.TrimPrefix(l, "cd "), " || exit 125")); len(w) > 0 {
				dir = w[0]
			}
		case strings.HasPrefix(l, "exec sh -c "):
			if w := words(strings.TrimSuffix(strings.TrimPrefix(l, "exec sh -c "), " </dev/null 2>&1")); len(w) > 0 {
				cmd = w[0]
			}
		}
	}
	if dir != "" && !s.isDir(s.real(dir, true)) {
		fmt.Fprintf(out, "sh: cd: %s: No such file or directory\n", dir)
		return 125, nil
	}
	return s.tasks.run(ctx, cmd, out)
}

// touch sets a file's time, as a write at t would have (scenario setup).
func (s *Server) touch(p string, t time.Time) {
	os.Chtimes(s.disk(s.real(p, true)), t, t)
}
