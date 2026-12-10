package deploy

import (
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
	"sort"
	"strings"

	"golang.org/x/text/unicode/norm"

	"github.com/rasalas/hoist/internal/meta"
	"github.com/rasalas/hoist/internal/remote"
)

// Expect is what a remote file should contain before a change: its content
// at the base commit, or what the deploy being rolled back wrote.
type Expect struct {
	Known   bool // false: there is nothing to compare with, drift is not checked
	Exists  bool
	Size    int64
	Sum     [32]byte
	Content []byte // optional, for diffs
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
	Item   Item
	Exists bool
	Size   int64
	Sum    [32]byte
	Saved  string // copy of the remote file, relative to the backup folder
	Base   Expect
	// Same means the server already has the new content; the upload can be skipped.
	Same bool
	// Drift explains why the item must not run without --force.
	Drift string
}

// Inspection is the remote state of a plan, taken before anything is changed.
type Inspection struct {
	States    []State
	Leftovers []string // temp files of interrupted runs in the folders the plan touches
	NewDirs   []string // folders the plan creates, parents first
	byRemote  map[string]int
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
	in := &Inspection{byRemote: map[string]int{}}
	dirs := map[string]bool{}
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
		for d := path.Dir(it.Remote); ; d = path.Dir(d) {
			dirs[d] = true
			if d == "." || d == "/" || d == path.Clean(root) || d == "" {
				break
			}
		}
	}
	progress(len(items), len(items))

	sorted := make([]string, 0, len(dirs))
	for d := range dirs {
		sorted = append(sorted, d)
	}
	sort.Strings(sorted) // parents before children
	for _, d := range sorted {
		entries, err := c.List(ctx, d)
		if errors.Is(err, fs.ErrNotExist) {
			in.NewDirs = append(in.NewDirs, d)
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("list %s: %w", d, err)
		}
		for _, e := range entries {
			if !e.IsDir && meta.IsLeftover(e.Name) {
				in.Leftovers = append(in.Leftovers, e.Path)
			}
		}
	}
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
	st.Saved = saved
	if st.Size, st.Sum, err = download(ctx, c, it.Remote, filepath.Join(dir, filepath.FromSlash(st.Saved))); err != nil {
		return st, fmt.Errorf("back up %s: %w", it.Remote, err)
	}
	if it.Op == Upload {
		if size, sum, err := hashFile(it.Local); err == nil && size == st.Size && sum == st.Sum {
			st.Same = true
			return st, nil
		}
	}
	if !st.Base.Known || st.Base.matches(st.Size, st.Sum) {
		return st, nil
	}
	if st.Base.Exists {
		st.Drift = "changed on the server since the base"
	} else {
		st.Drift = "already exists on the server with different content"
	}
	return st, nil
}

// savedNames picks where each item's server copy goes in the backup folder:
// files/<rel>, readable, unless the path would land on the same file as an
// earlier item on a case-insensitive disk (Foo.php and foo.php, or a file
// and a folder that differ in case). Such an item goes to case/<sha256 of rel>;
// the manifest records the name, so rollback finds it.
func savedNames(items []Item) []string {
	out := make([]string, len(items))
	files, dirs := map[string]bool{}, map[string]bool{}
	for i, it := range items {
		key := foldPath(it.Rel)
		clash := files[key] || dirs[key]
		for d := path.Dir(key); d != "." && d != "/" && !clash; d = path.Dir(d) {
			clash = files[d]
		}
		if clash {
			sum := sha256.Sum256([]byte(it.Rel))
			out[i] = "case/" + hex.EncodeToString(sum[:])
			continue
		}
		out[i] = "files/" + strings.TrimPrefix(path.Clean("/"+it.Rel), "/")
		files[key] = true
		for d := path.Dir(key); d != "." && d != "/"; d = path.Dir(d) {
			dirs[d] = true
		}
	}
	return out
}

// foldPath is how a case-insensitive, normalization-insensitive disk (APFS, NTFS) sees a path.
func foldPath(rel string) string { return strings.ToLower(norm.NFC.String(rel)) }

func download(ctx context.Context, c remote.Client, remotePath, dest string) (int64, [32]byte, error) {
	var sum [32]byte
	if err := os.MkdirAll(filepath.Dir(dest), 0o700); err != nil {
		return 0, sum, err
	}
	f, err := os.OpenFile(dest, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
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
