// Package remotetest provides an in-memory remote.Client and a fault
// injector for tests.
package remotetest

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"path"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/rasalas/hoist/internal/remote"
)

// Mem is an in-memory server. Paths are cleaned; "" and "." are the login directory.
type Mem struct {
	mu    sync.Mutex
	Files map[string][]byte
	Dirs  map[string]bool
	Links map[string]string    // symlink → target as stored; only ShellMem makes them
	Times map[string]time.Time // modification times; each write advances a fake clock by a minute
	clock time.Time
	exact map[string]time.Time // real write times, for Exact
}

// NewMem returns an empty server with the given files.
func NewMem(files map[string]string) *Mem {
	m := &Mem{Files: map[string][]byte{}, Dirs: map[string]bool{}, Times: map[string]time.Time{}, clock: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC),
		exact: map[string]time.Time{}}
	for p, c := range files {
		m.put(clean(p), []byte(c))
	}
	return m
}

// real resolves symlinks in p's folders, and in p itself when follow is set.
func (m *Mem) real(p string, follow bool) string {
	p = clean(p)
	for range 40 {
		segs := strings.Split(p, "/")
		changed := false
		for i := 1; i <= len(segs); i++ {
			if i == len(segs) && !follow {
				break
			}
			prefix := strings.Join(segs[:i], "/")
			if prefix == "" {
				continue
			}
			target, ok := m.Links[prefix]
			if !ok {
				continue
			}
			if !path.IsAbs(target) {
				target = path.Join(path.Dir(prefix), target)
			}
			p = clean(path.Join(append([]string{target}, segs[i:]...)...))
			changed = true
			break
		}
		if !changed {
			return p
		}
	}
	return p
}

func clean(p string) string {
	if p == "" {
		return "."
	}
	return path.Clean(p)
}

func (m *Mem) put(p string, data []byte) {
	m.Files[p] = data
	m.touch(p)
	for d := path.Dir(p); d != "." && d != "/"; d = path.Dir(d) {
		m.Dirs[d] = true
	}
}

// Put writes a file as another program on the server would, creating its folders.
func (m *Mem) Put(p, content string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.put(m.real(p, true), []byte(content))
}

// Rewrite replaces a file's content and keeps its modification time, as a
// listing with minute precision shows a write within the same minute. Exact
// shows the write.
func (m *Mem) Rewrite(p, content string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	p = m.real(p, true)
	m.Files[p] = []byte(content)
	m.exact[p] = time.Now()
}

// Age moves the real write times of every file d into the past, as if
// they were written before the test started.
func (m *Mem) Age(d time.Duration) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for p, t := range m.exact {
		m.exact[p] = t.Add(-d)
	}
}

// Exact is a server whose listings show the fake minutes of Mem while
// ModTime (MLST, MDTM) shows the real write time to the second.
type Exact struct{ *Mem }

func (e Exact) ModTime(ctx context.Context, p string) (time.Time, error) {
	if err := ctx.Err(); err != nil {
		return time.Time{}, err
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	p = e.real(p, true)
	if _, ok := e.Files[p]; !ok {
		return time.Time{}, &fs.PathError{Op: "mdtm", Path: p, Err: fs.ErrNotExist}
	}
	t, ok := e.exact[p]
	if !ok {
		t = time.Now() // written by a shell command: as new as can be
	}
	return t.UTC().Truncate(time.Second), nil
}

// Get returns a file's content and whether it exists.
func (m *Mem) Get(p string) (string, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	b, ok := m.Files[m.real(p, true)]
	return string(b), ok
}

// Paths lists all files, sorted.
func (m *Mem) Paths() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []string
	for p := range m.Files {
		out = append(out, p)
	}
	sort.Strings(out)
	return out
}

func (m *Mem) touch(p string) {
	m.clock = m.clock.Add(time.Minute)
	m.Times[p] = m.clock
	m.exact[p] = time.Now()
}

func (m *Mem) dirExists(d string) bool { return d == "." || d == "/" || m.Dirs[d] }

func (m *Mem) List(ctx context.Context, dir string) ([]remote.Entry, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	asked := clean(dir)
	dir = m.real(dir, true)
	if !m.dirExists(dir) {
		return nil, &fs.PathError{Op: "list", Path: dir, Err: fs.ErrNotExist}
	}
	var out []remote.Entry
	child := func(p string) bool { return path.Dir(p) == dir }
	shown := func(p string) string { return path.Join(asked, path.Base(p)) }
	for p, b := range m.Files {
		if child(p) {
			out = append(out, remote.Entry{Name: path.Base(p), Path: shown(p), Size: int64(len(b)), ModTime: m.Times[p]})
		}
	}
	for d := range m.Dirs {
		if child(d) {
			out = append(out, remote.Entry{Name: path.Base(d), Path: shown(d), IsDir: true})
		}
	}
	for l := range m.Links {
		if child(l) {
			out = append(out, remote.Entry{Name: path.Base(l), Path: shown(l), IsLink: true, IsDir: m.dirExists(m.real(l, true))})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

func (m *Mem) Stat(ctx context.Context, p string) (remote.Entry, error) {
	if err := ctx.Err(); err != nil {
		return remote.Entry{}, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	p = m.real(p, true)
	if b, ok := m.Files[p]; ok {
		return remote.Entry{Name: path.Base(p), Path: p, Size: int64(len(b)), ModTime: m.Times[p]}, nil
	}
	if m.Dirs[p] {
		return remote.Entry{Name: path.Base(p), Path: p, IsDir: true}, nil
	}
	return remote.Entry{}, &fs.PathError{Op: "stat", Path: p, Err: fs.ErrNotExist}
}

func (m *Mem) MkdirAll(ctx context.Context, dir string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for d := m.real(dir, true); d != "." && d != "/"; d = path.Dir(d) {
		if _, isFile := m.Files[d]; isFile {
			return fmt.Errorf("mkdir %s: file exists", d)
		}
		m.Dirs[d] = true
	}
	return nil
}

func (m *Mem) Upload(ctx context.Context, r io.Reader, p string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	data, err := io.ReadAll(r)
	if err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	p = m.real(p, true)
	if !m.dirExists(path.Dir(p)) {
		return &fs.PathError{Op: "upload", Path: p, Err: fs.ErrNotExist}
	}
	m.Files[p] = data
	m.touch(p)
	return nil
}

func (m *Mem) Download(ctx context.Context, p string, w io.Writer, limit int64) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	m.mu.Lock()
	b, ok := m.Files[m.real(p, true)]
	m.mu.Unlock()
	if !ok {
		return &fs.PathError{Op: "download", Path: p, Err: fs.ErrNotExist}
	}
	if limit > 0 && int64(len(b)) > limit {
		b = b[:limit]
	}
	_, err := io.Copy(w, bytes.NewReader(b))
	return err
}

func (m *Mem) Remove(ctx context.Context, p string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	p = m.real(p, false)
	if _, ok := m.Links[p]; ok {
		delete(m.Links, p)
		return nil
	}
	if _, ok := m.Files[p]; !ok {
		return &fs.PathError{Op: "remove", Path: p, Err: fs.ErrNotExist}
	}
	delete(m.Files, p)
	delete(m.Times, p)
	return nil
}

func (m *Mem) Rename(ctx context.Context, from, to string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	from, to = m.real(from, false), m.real(to, false)
	b, ok := m.Files[from]
	if !ok {
		return &fs.PathError{Op: "rename", Path: from, Err: fs.ErrNotExist}
	}
	if !m.dirExists(path.Dir(to)) {
		return &fs.PathError{Op: "rename", Path: to, Err: fs.ErrNotExist}
	}
	delete(m.Files, from)
	m.Files[to] = b
	m.Times[to] = m.Times[from]
	delete(m.Times, from)
	m.exact[to] = m.exact[from]
	delete(m.exact, from)
	return nil
}

func (m *Mem) RemoveDir(ctx context.Context, dir string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	dir = m.real(dir, false)
	if !m.Dirs[dir] {
		return &fs.PathError{Op: "rmdir", Path: dir, Err: fs.ErrNotExist}
	}
	for p := range m.Files {
		if strings.HasPrefix(p, dir+"/") {
			return fmt.Errorf("rmdir %s: directory not empty", dir)
		}
	}
	for d := range m.Dirs {
		if strings.HasPrefix(d, dir+"/") {
			return fmt.Errorf("rmdir %s: directory not empty", dir)
		}
	}
	for l := range m.Links {
		if strings.HasPrefix(l, dir+"/") {
			return fmt.Errorf("rmdir %s: directory not empty", dir)
		}
	}
	delete(m.Dirs, dir)
	return nil
}

func (m *Mem) Close() error     { return nil }
func (m *Mem) Security() string { return "memory" }
func (m *Mem) Plaintext() bool  { return false }

// Faults wraps a client and fails chosen calls. A hook returning a non-nil
// error makes the call fail without reaching the wrapped client.
type Faults struct {
	remote.Client
	OnUpload   func(p string) error
	OnRename   func(from, to string) error
	OnRemove   func(p string) error
	OnDownload func(p string) error
	Calls      []string // "op path" for every call that reached the hooks
}

// ModTime forwards to the wrapped client.
func (f *Faults) ModTime(ctx context.Context, p string) (time.Time, error) {
	return remote.ModTime(ctx, f.Client, p)
}

// ErrInjected is the error the helpers below return.
var ErrInjected = errors.New("injected failure")

// FailOn returns a hook that fails when the path ends with suffix.
func FailOn(suffix string) func(string) error {
	return func(p string) error {
		if strings.HasSuffix(p, suffix) {
			return ErrInjected
		}
		return nil
	}
}

func (f *Faults) Upload(ctx context.Context, r io.Reader, p string) error {
	f.Calls = append(f.Calls, "upload "+p)
	if f.OnUpload != nil {
		if err := f.OnUpload(p); err != nil {
			return err
		}
	}
	return f.Client.Upload(ctx, r, p)
}

func (f *Faults) Rename(ctx context.Context, from, to string) error {
	f.Calls = append(f.Calls, "rename "+from+" "+to)
	if f.OnRename != nil {
		if err := f.OnRename(from, to); err != nil {
			return err
		}
	}
	return f.Client.Rename(ctx, from, to)
}

func (f *Faults) Remove(ctx context.Context, p string) error {
	f.Calls = append(f.Calls, "remove "+p)
	if f.OnRemove != nil {
		if err := f.OnRemove(p); err != nil {
			return err
		}
	}
	return f.Client.Remove(ctx, p)
}

func (f *Faults) Download(ctx context.Context, p string, w io.Writer, limit int64) error {
	if f.OnDownload != nil {
		if err := f.OnDownload(p); err != nil {
			return err
		}
	}
	return f.Client.Download(ctx, p, w, limit)
}
