package deploy

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/rasalas/hoist/internal/casefold"
	"github.com/rasalas/hoist/internal/conflict"
	"github.com/rasalas/hoist/internal/meta"
	"github.com/rasalas/hoist/internal/private"
	"github.com/rasalas/hoist/internal/remote"
)

// Expect is what a remote file should contain before a change: its content
// at the base commit, or what the deploy being rolled back wrote.
type Expect struct {
	Known   bool // false: there is nothing to compare with, drift is not checked
	Exists  bool
	Size    int64
	Sum     [32]byte
	Content []byte // optional: for diffs, and to accept it with other line endings (ADR 054)
	// Since names what the expectation stands for in drift messages; "" means the base.
	Since string
	// Pulled is the sha256 (hex) of server content hoist pull merged; a
	// server file holding it is expected too (ADR 045).
	Pulled     string
	pulledCopy func() ([]byte, bool) // the content Pulled names
	// Earlier calls match with other content that is expected too, until one
	// matches: every version git ever had of an ignored copy (ADR 055).
	Earlier func(match func(content []byte) bool) error
	// Differs replaces the drift message for other content.
	Differs string
}

// ExpectContent expects exactly b.
func ExpectContent(b []byte) Expect {
	return Expect{Known: true, Exists: true, Size: int64(len(b)), Sum: sha256.Sum256(b), Content: b}
}

// ExpectAbsent expects no file.
func ExpectAbsent() Expect { return Expect{Known: true} }

func (e Expect) matches(size int64, sum [32]byte) bool {
	return e.Exists && e.Size == size && e.Sum == sum
}

// BaseFunc returns the expectation for one item.
type BaseFunc func(it Item) (Expect, error)

// State is what Inspect found on the server for one item.
type State struct {
	Item    Item
	Exists  bool
	Size    int64
	Sum     [32]byte
	ModTime time.Time // from the server's Stat, zero when it gives none
	Saved   string    // copy of the remote file, relative to the backup folder
	Base    Expect
	// Same means the server already has the new content; the upload can be skipped.
	Same bool
	// Drift explains why the item must not run without --force.
	Drift string
	// Pulled means the server holds what hoist pull merged into the local file.
	Pulled bool
	// LineEndings is the style (CRLF, LF, mixed) of a server copy that differs
	// from what was expected only in line endings, which is not drift; else "".
	LineEndings string
	// Conflict is the line of the first unresolved conflict block in an
	// upload that Spec.Conflicts checks, 0 without one (ADR 058).
	Conflict int
}

// Inspection is the remote state of a plan, taken before anything is changed.
type Inspection struct {
	States    []State
	Leftovers []string // temp files of interrupted runs in the folders the plan touches
	NewDirs   []string // folders the plan creates, parents first
	// Paired are deletes of server files that differ from an upload only in
	// case and are not in the local tree (Spec.CaseTwin).
	Paired []Item
	// CaseClashes name paths the server would end up with that differ only in case.
	CaseClashes []string
	// Implied are deletes the strategy found itself: files of the live
	// release the new one no longer has (releases).
	Implied []Item
	// Release is what a release strategy found on the server; nil otherwise.
	Release *ReleaseState
	// ExtraDrift blocks the run unless forced, like Spec.ExtraDrift.
	ExtraDrift []State
	// Docroot is what hoist docroot found at the docroot (DocrootState.String).
	Docroot  string
	byRemote map[string]int
	listed   map[string][]remote.Entry // folder listings, by folder
	listedAt map[string]time.Time      // when each folder was listed (local clock)
}

// State returns the state for a remote path.
func (in *Inspection) State(remotePath string) (State, bool) {
	i, ok := in.byRemote[remotePath]
	if !ok {
		return State{}, false
	}
	return in.States[i], true
}

// Drifted lists the states that block a run.
func (in *Inspection) Drifted(items []Item) []State {
	var out []State
	for _, it := range items {
		if st, ok := in.State(it.Remote); ok && st.Drift != "" {
			out = append(out, st)
		}
	}
	return out
}

// Inspect looks at every remote file the items would overwrite or delete:
// it downloads existing ones into dir (the backup folder) and compares them
// with base and with the new content. root is the remote root.
func Inspect(ctx context.Context, c remote.Client, root string, items []Item, base BaseFunc, dir string, progress func(done, total int)) (*Inspection, error) {
	if progress == nil {
		progress = func(int, int) {}
	}
	in := &Inspection{byRemote: map[string]int{}, listed: map[string][]remote.Entry{}, listedAt: map[string]time.Time{}}
	dirs := map[string]bool{}
	for _, it := range items {
		for d := path.Dir(it.Remote); ; d = path.Dir(d) {
			dirs[d] = true
			if d == "." || d == "/" || d == path.Clean(root) || d == "" {
				break
			}
		}
	}
	sorted := make([]string, 0, len(dirs))
	for d := range dirs {
		sorted = append(sorted, d)
	}
	sort.Strings(sorted) // parents before children
	// Folders are listed before the files are read: the re-check before the
	// swap compares with these listings (ADR 046).
	for _, d := range sorted {
		in.listedAt[d] = time.Now()
		entries, err := c.List(ctx, d)
		if errors.Is(err, fs.ErrNotExist) {
			in.NewDirs = append(in.NewDirs, d)
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("list %s: %w", d, err)
		}
		in.listed[d] = entries
		for _, e := range entries {
			if !e.IsDir && meta.IsLeftover(e.Name) {
				in.Leftovers = append(in.Leftovers, e.Path)
			}
		}
	}
	saved := savedNames(items)
	for i, it := range items {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		progress(i, len(items))
		st, err := inspectOne(ctx, c, it, base, dir, saved[i])
		if err != nil {
			return nil, err
		}
		in.byRemote[it.Remote] = len(in.States)
		in.States = append(in.States, st)
	}
	progress(len(items), len(items))
	return in, nil
}

func inspectOne(ctx context.Context, c remote.Client, it Item, base BaseFunc, dir, saved string) (State, error) {
	st := State{Item: it}
	var err error
	if base != nil {
		if st.Base, err = base(it); err != nil {
			return st, fmt.Errorf("%s: base: %w", it.Rel, err)
		}
	}
	e, err := c.Stat(ctx, it.Remote)
	if errors.Is(err, fs.ErrNotExist) {
		return st, nil
	}
	if err != nil {
		return st, fmt.Errorf("check %s: %w", it.Remote, err)
	}
	if e.IsDir {
		return st, fmt.Errorf("%s is a folder on the server", it.Remote)
	}
	st.Exists = true
	st.ModTime = e.ModTime
	st.Saved = saved
	if st.Size, st.Sum, err = download(ctx, c, it.Remote, filepath.Join(dir, filepath.FromSlash(st.Saved))); err != nil {
		return st, fmt.Errorf("back up %s: %w", it.Remote, err)
	}
	if it.Op == Upload {
		size, sum, line, err := hashText(it.Local)
		if err == nil && size == st.Size && sum == st.Sum {
			st.Same = true
			return st, nil
		}
		st.Conflict = line
	}
	if !st.Base.Known || st.Base.matches(st.Size, st.Sum) {
		return st, nil
	}
	if st.Base.Pulled != "" && st.Base.Pulled == hexSum(st.Sum) {
		st.Pulled = true
		return st, nil
	}
	switch {
	case st.Base.Differs != "":
		st.Drift = st.Base.Differs
	case st.Base.Exists:
		since := st.Base.Since
		if since == "" {
			since = "the base"
		}
		st.Drift = "changed on the server since " + since
	default:
		st.Drift = "already exists on the server with different content"
	}
	return st, st.acceptLineEndings(filepath.Join(dir, filepath.FromSlash(st.Saved)))
}

// savedNames picks where each item's server copy goes in the backup folder
// (ADR 025): files/<rel>, or case/<sha256> when it collides on a
// case-insensitive disk. The manifest records the name, so rollback finds it.
func savedNames(items []Item) []string {
	rels := make([]string, len(items))
	for i, it := range items {
		rels[i] = it.Rel
	}
	return casefold.Names(rels)
}

func download(ctx context.Context, c remote.Client, remotePath, dest string) (int64, [32]byte, error) {
	var sum [32]byte
	if err := private.MkdirAll(filepath.Dir(dest)); err != nil {
		return 0, sum, err
	}
	f, err := private.OpenFile(dest, os.O_WRONLY|os.O_CREATE|os.O_TRUNC)
	if err != nil {
		return 0, sum, err
	}
	h := sha256.New()
	cw := &countWriter{w: io.MultiWriter(f, h)}
	err = c.Download(ctx, remotePath, cw, 0)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		_ = os.Remove(dest)
		return 0, sum, err
	}
	copy(sum[:], h.Sum(nil))
	return cw.n, sum, nil
}

func hashFile(p string) (int64, [32]byte, error) {
	var sum [32]byte
	f, err := os.Open(p)
	if err != nil {
		return 0, sum, err
	}
	defer f.Close()
	h := sha256.New()
	n, err := io.Copy(h, f)
	copy(sum[:], h.Sum(nil))
	return n, sum, err
}

// hashText is hashFile, and the line of the first conflict block in the file.
func hashText(p string) (size int64, sum [32]byte, line int, err error) {
	f, err := os.Open(p)
	if err != nil {
		return 0, sum, 0, err
	}
	defer f.Close()
	h := sha256.New()
	var s conflict.Scanner
	size, err = io.Copy(io.MultiWriter(h, &s), f)
	copy(sum[:], h.Sum(nil))
	return size, sum, s.Line(), err
}

type countWriter struct {
	w io.Writer
	n int64
}

func (c *countWriter) Write(p []byte) (int, error) {
	n, err := c.w.Write(p)
	c.n += int64(n)
	return n, err
}

// InspectDirs checks folders a run will create: missing levels go to
// NewDirs (parents first), and a file in the way is an error.
func InspectDirs(ctx context.Context, c remote.Client, dirs []string) (*Inspection, error) {
	in := &Inspection{byRemote: map[string]int{}}
	seen := map[string]bool{}
	for _, d := range dirs {
		var missing []string
		for p := path.Clean(d); p != "/" && p != "." && p != ""; p = path.Dir(p) {
			e, err := c.Stat(ctx, p)
			if errors.Is(err, fs.ErrNotExist) {
				missing = append(missing, p)
				continue
			}
			if err != nil {
				return nil, fmt.Errorf("check %s: %w", p, err)
			}
			if !e.IsDir {
				return nil, fmt.Errorf("%s is a file, not a folder", p)
			}
			break
		}
		for i := len(missing) - 1; i >= 0; i-- {
			if !seen[missing[i]] {
				seen[missing[i]] = true
				in.NewDirs = append(in.NewDirs, missing[i])
			}
		}
	}
	return in, nil
}

// EmptiedDirs are the folders a run leaves empty, deepest first: below the
// remote root, above a delete of an include file or ignored copy, and
// listing only such deletes, leftovers in gone and folders that are emptied
// too. A folder that an upload or a new folder lands in is kept.
func (in *Inspection) EmptiedDirs(root string, ups, dels []Item, gone, mkdirs []string) []string {
	root = path.Clean(root)
	above := func(p string, each func(d string)) {
		for d := path.Dir(p); d != root && d != "." && d != "/" && d != ""; d = path.Dir(d) {
			each(d)
		}
	}
	removed, cand, keep := map[string]bool{}, map[string]bool{}, map[string]bool{}
	for _, it := range dels {
		if it.Ignored && keepsFolder(path.Base(it.Remote)) {
			d := path.Dir(it.Remote)
			keep[d] = true
			above(d, func(d string) { keep[d] = true })
		}
		if it.Include || it.Ignored {
			removed[it.Remote] = true
			above(it.Remote, func(d string) { cand[d] = true })
		}
	}
	if len(cand) == 0 {
		return nil
	}
	for _, g := range gone {
		removed[g] = true
	}
	for _, it := range ups {
		above(it.Remote, func(d string) { keep[d] = true })
	}
	for _, d := range mkdirs {
		keep[path.Clean(d)] = true
		above(d, func(d string) { keep[d] = true })
	}
	order := make([]string, 0, len(cand))
	for d := range cand {
		order = append(order, d)
	}
	sort.Slice(order, func(i, j int) bool {
		di, dj := strings.Count(order[i], "/"), strings.Count(order[j], "/")
		if di != dj {
			return di > dj
		}
		return order[i] < order[j]
	})
	emptied := map[string]bool{}
	var out []string
	for _, d := range order {
		entries, listed := in.listed[d]
		rel := d
		if root != "." && root != "" {
			rel = strings.TrimPrefix(strings.TrimPrefix(d, root), "/")
		}
		if !listed || keep[d] || meta.IsReserved(rel) {
			continue
		}
		ok := true
		for _, e := range entries {
			if e.Name == "." || e.Name == ".." {
				continue
			}
			p := path.Join(d, e.Name)
			if (e.IsDir && !emptied[p]) || (!e.IsDir && !removed[p]) {
				ok = false
				break
			}
		}
		if ok {
			emptied[d] = true
			out = append(out, d)
		}
	}
	return out
}
