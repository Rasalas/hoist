package demo

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/rasalas/hoist/internal/remote"
)

// Server is the simulated server of a demo session: the folder server/ of the
// session holds its files, links.json its symlinks (they never exist on disk,
// so nothing can point outside the folder). Every process of the session sees
// the same state. It implements remote.ShellClient; commands are simulated.
type Server struct {
	root  string // folder that is "/" on the server
	links string // links.json
	pace  pace
	tasks *taskSim

	mu sync.Mutex // links.json within this process; lockFile across processes
}

var _ remote.ShellClient = (*Server)(nil)

// newServer opens the server folders of a session.
func newServer(dir string, p pace, tasks *taskSim) *Server {
	return &Server{root: filepath.Join(dir, "server"), links: filepath.Join(dir, "links.json"), pace: p, tasks: tasks}
}

// Home is the login folder.
func (s *Server) Home() string { return "/" }

func (s *Server) Security() string {
	return "demo server, simulated on this machine"
}
func (s *Server) Plaintext() bool { return false }
func (s *Server) Close() error    { return nil }

// clean makes p absolute; relative paths start at the login folder "/".
func clean(p string) string { return path.Clean("/" + p) }

// disk maps a resolved server path into the server folder; Clean of an
// absolute path never climbs above "/".
func (s *Server) disk(p string) string {
	return filepath.Join(s.root, filepath.FromSlash(strings.TrimPrefix(clean(p), "/")))
}

func (s *Server) readLinks() map[string]string {
	l := map[string]string{}
	if b, err := os.ReadFile(s.links); err == nil {
		_ = json.Unmarshal(b, &l)
	}
	return l
}

// editLinks changes links.json under the session's lock.
func (s *Server) editLinks(fn func(l map[string]string) (bool, error)) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	unlock, err := lockFile(s.links + ".lock")
	if err != nil {
		return err
	}
	defer unlock()
	l := s.readLinks()
	changed, err := fn(l)
	if err != nil || !changed {
		return err
	}
	b, err := json.MarshalIndent(l, "", "  ")
	if err != nil {
		return err
	}
	tmp := s.links + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, s.links)
}

// lockFile takes a lock that other processes of the session respect; a lock
// older than ten seconds belongs to a process that died.
func lockFile(p string) (func(), error) {
	deadline := time.Now().Add(10 * time.Second)
	for {
		f, err := os.OpenFile(p, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err == nil {
			f.Close()
			return func() { os.Remove(p) }, nil
		}
		if !errors.Is(err, fs.ErrExist) {
			return nil, err
		}
		if st, err := os.Stat(p); err == nil && time.Since(st.ModTime()) > 10*time.Second {
			os.Remove(p)
			continue
		}
		if time.Now().After(deadline) {
			return nil, fmt.Errorf("the demo server is busy (%s)", p)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// resolve follows links in p's folders, and in p itself with follow.
func resolve(links map[string]string, p string, follow bool) string {
	p = clean(p)
	for range 40 {
		segs := strings.Split(strings.TrimPrefix(p, "/"), "/")
		changed := false
		for i := 1; i <= len(segs); i++ {
			if i == len(segs) && !follow {
				break
			}
			prefix := "/" + strings.Join(segs[:i], "/")
			target, ok := links[prefix]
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

func (s *Server) real(p string, follow bool) string { return resolve(s.readLinks(), p, follow) }

func notExist(op, p string) error { return &fs.PathError{Op: op, Path: p, Err: fs.ErrNotExist} }

func (s *Server) isDir(p string) bool {
	st, err := os.Stat(s.disk(p))
	return err == nil && st.IsDir()
}

func (s *Server) List(ctx context.Context, dir string) ([]remote.Entry, error) {
	if err := s.pace.op(ctx); err != nil {
		return nil, err
	}
	links := s.readLinks()
	asked := clean(dir)
	real := resolve(links, dir, true)
	des, err := os.ReadDir(s.disk(real))
	if err != nil {
		return nil, notExist("list", dir)
	}
	var out []remote.Entry
	for _, de := range des {
		info, err := de.Info()
		if err != nil {
			continue
		}
		e := remote.Entry{Name: de.Name(), Path: path.Join(asked, de.Name()), ModTime: info.ModTime(), IsDir: de.IsDir()}
		if !e.IsDir {
			e.Size = info.Size()
		}
		out = append(out, e)
	}
	for l := range links {
		if path.Dir(l) == real {
			out = append(out, remote.Entry{Name: path.Base(l), Path: path.Join(asked, path.Base(l)), IsLink: true,
				IsDir: s.isDir(resolve(links, l, true))})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

func (s *Server) Stat(ctx context.Context, p string) (remote.Entry, error) {
	if err := s.pace.op(ctx); err != nil {
		return remote.Entry{}, err
	}
	real := s.real(p, true)
	st, err := os.Stat(s.disk(real))
	if err != nil {
		return remote.Entry{}, notExist("stat", p)
	}
	e := remote.Entry{Name: path.Base(real), Path: real, ModTime: st.ModTime(), IsDir: st.IsDir()}
	if !e.IsDir {
		e.Size = st.Size()
	}
	return e, nil
}

func (s *Server) MkdirAll(ctx context.Context, dir string) error {
	if err := s.pace.op(ctx); err != nil {
		return err
	}
	return os.MkdirAll(s.disk(s.real(dir, true)), 0o755)
}

func (s *Server) Upload(ctx context.Context, r io.Reader, p string) error {
	data, err := io.ReadAll(r)
	if err != nil {
		return err
	}
	if err := s.pace.transfer(ctx, len(data)); err != nil {
		return err
	}
	real := s.real(p, true)
	if !s.isDir(path.Dir(real)) {
		return notExist("upload", p)
	}
	return os.WriteFile(s.disk(real), data, 0o644)
}

func (s *Server) Download(ctx context.Context, p string, w io.Writer, limit int64) error {
	b, err := os.ReadFile(s.disk(s.real(p, true)))
	if err != nil {
		return notExist("download", p)
	}
	if limit > 0 && int64(len(b)) > limit {
		b = b[:limit]
	}
	if err := s.pace.transfer(ctx, len(b)); err != nil {
		return err
	}
	_, err = w.Write(b)
	return err
}

func (s *Server) Remove(ctx context.Context, p string) error {
	if err := s.pace.op(ctx); err != nil {
		return err
	}
	var gone bool
	if err := s.editLinks(func(l map[string]string) (bool, error) {
		real := resolve(l, p, false)
		if _, ok := l[real]; ok {
			delete(l, real)
			gone = true
		}
		return gone, nil
	}); err != nil || gone {
		return err
	}
	d := s.disk(s.real(p, false))
	st, err := os.Lstat(d)
	if err != nil {
		return notExist("remove", p)
	}
	if st.IsDir() {
		return fmt.Errorf("remove %s: is a directory", p)
	}
	return os.Remove(d)
}

func (s *Server) Rename(ctx context.Context, from, to string) error {
	if err := s.pace.op(ctx); err != nil {
		return err
	}
	return s.move(from, to, false)
}

func (s *Server) RemoveDir(ctx context.Context, dir string) error {
	if err := s.pace.op(ctx); err != nil {
		return err
	}
	links := s.readLinks()
	real := resolve(links, dir, false)
	for l := range links {
		if strings.HasPrefix(l, real+"/") {
			return fmt.Errorf("rmdir %s: directory not empty", dir)
		}
	}
	d := s.disk(real)
	st, err := os.Stat(d)
	if err != nil || !st.IsDir() {
		return notExist("rmdir", dir)
	}
	if real == "/" {
		return fmt.Errorf("rmdir /: refused")
	}
	if err := os.Remove(d); err != nil {
		return fmt.Errorf("rmdir %s: directory not empty", dir)
	}
	return nil
}

func (s *Server) Symlink(ctx context.Context, target, link string) error {
	if err := s.pace.op(ctx); err != nil {
		return err
	}
	return s.editLinks(func(l map[string]string) (bool, error) {
		real := resolve(l, link, false)
		if _, ok := l[real]; ok {
			return false, &fs.PathError{Op: "symlink", Path: link, Err: fs.ErrExist}
		}
		if _, err := os.Lstat(s.disk(real)); err == nil {
			return false, &fs.PathError{Op: "symlink", Path: link, Err: fs.ErrExist}
		}
		if !s.isDir(path.Dir(real)) {
			return false, notExist("symlink", link)
		}
		l[real] = target
		return true, nil
	})
}

func (s *Server) ReadLink(ctx context.Context, p string) (string, error) {
	if err := s.pace.op(ctx); err != nil {
		return "", err
	}
	l := s.readLinks()
	t, ok := l[resolve(l, p, false)]
	if !ok {
		return "", notExist("readlink", p)
	}
	return t, nil
}

func (s *Server) PosixRename(ctx context.Context, from, to string) error {
	if err := s.pace.op(ctx); err != nil {
		return err
	}
	return s.move(from, to, true)
}

// move renames a file, link or folder. posix replaces an existing link,
// file or empty folder at to, as rename(2) does.
func (s *Server) move(from, to string, posix bool) error {
	return s.editLinks(func(l map[string]string) (bool, error) {
		from, to := resolve(l, from, false), resolve(l, to, false)
		if from == "/" || to == "/" {
			return false, fmt.Errorf("rename %s: refused", from)
		}
		if !s.isDir(path.Dir(to)) {
			return false, notExist("rename", to)
		}
		_, fromLink := l[from]
		fromStat, fromErr := os.Lstat(s.disk(from))
		if !fromLink && fromErr != nil {
			return false, notExist("rename", from)
		}
		fromDir := !fromLink && fromStat.IsDir()
		_, toLink := l[to]
		if toStat, err := os.Lstat(s.disk(to)); err == nil {
			switch {
			case toStat.IsDir() && !fromDir:
				return false, fmt.Errorf("rename %s: %s is a directory", from, to)
			case toStat.IsDir() && !posix:
				return false, fmt.Errorf("rename %s: %s exists", from, to)
			case toStat.IsDir():
				if err := os.Remove(s.disk(to)); err != nil {
					return false, fmt.Errorf("rename %s: directory %s not empty", from, to)
				}
			case fromLink:
				if err := os.Remove(s.disk(to)); err != nil {
					return false, err
				}
			}
		}
		changed := false
		if toLink {
			delete(l, to)
			changed = true
		}
		if fromLink {
			l[to] = l[from]
			delete(l, from)
			return true, nil
		}
		if err := os.Rename(s.disk(from), s.disk(to)); err != nil {
			return changed, err
		}
		for p, t := range l {
			if strings.HasPrefix(p, from+"/") {
				l[to+p[len(from):]] = t
				delete(l, p)
				changed = true
			}
		}
		return changed, nil
	})
}

// Put writes a file as someone else on the server would (scenario setup).
func (s *Server) Put(p, content string) error {
	d := s.disk(s.real(p, true))
	if err := os.MkdirAll(filepath.Dir(d), 0o755); err != nil {
		return err
	}
	return os.WriteFile(d, []byte(content), 0o644)
}

// Get reads a file (tests).
func (s *Server) Get(p string) (string, bool) {
	b, err := os.ReadFile(s.disk(s.real(p, true)))
	return string(b), err == nil
}

// Link is a link's target (tests).
func (s *Server) Link(p string) (string, bool) {
	l := s.readLinks()
	t, ok := l[resolve(l, p, false)]
	return t, ok
}

// fileOnly is the server as an FTP or SFTP login sees it: no commands, no links.
type fileOnly struct{ remote.Client }

func (f fileOnly) Home() string { return "/" }
