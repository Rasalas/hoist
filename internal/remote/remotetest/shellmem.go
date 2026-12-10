package remotetest

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"strings"

	"github.com/rasalas/hoist/internal/remote"
)

// ShellMem is Mem with symlinks and a pluggable command runner: a
// remote.ShellClient for tests of protocol ssh.
type ShellMem struct {
	*Mem
	// Run answers Exec; nil fails every command.
	Run      func(ctx context.Context, cmd string, o remote.ExecOptions) (int, error)
	Commands []string // every command, in order
}

var _ remote.ShellClient = (*ShellMem)(nil)

// NewShellMem returns a server with the given files and no links.
func NewShellMem(files map[string]string) *ShellMem {
	m := NewMem(files)
	m.Links = map[string]string{}
	return &ShellMem{Mem: m}
}

// ErrNoExec is what Exec returns without a handler.
var ErrNoExec = errors.New("remotetest: no exec handler")

func (s *ShellMem) Security() string { return "SSH (memory)" }

func (s *ShellMem) Exec(ctx context.Context, cmd string, o remote.ExecOptions) (int, error) {
	if err := ctx.Err(); err != nil {
		return -1, err
	}
	s.mu.Lock()
	s.Commands = append(s.Commands, cmd)
	run := s.Run
	s.mu.Unlock()
	if run == nil {
		return -1, ErrNoExec
	}
	return run(ctx, cmd, o)
}

func (s *ShellMem) exists(p string) bool {
	_, f := s.Files[p]
	_, l := s.Links[p]
	return f || l || s.Dirs[p]
}

func (s *ShellMem) Symlink(ctx context.Context, target, link string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	link = s.real(link, false)
	if s.exists(link) {
		return &fs.PathError{Op: "symlink", Path: link, Err: fs.ErrExist}
	}
	if !s.dirExists(path.Dir(link)) {
		return &fs.PathError{Op: "symlink", Path: link, Err: fs.ErrNotExist}
	}
	s.Links[link] = target
	return nil
}

func (s *ShellMem) ReadLink(ctx context.Context, p string) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	t, ok := s.Links[s.real(p, false)]
	if !ok {
		return "", &fs.PathError{Op: "readlink", Path: p, Err: fs.ErrNotExist}
	}
	return t, nil
}

// PosixRename replaces to with from: a file, a link or a whole folder.
// Like rename(2), a folder only replaces a missing or empty one.
func (s *ShellMem) PosixRename(ctx context.Context, from, to string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	from, to = s.real(from, false), s.real(to, false)
	if !s.exists(from) {
		return &fs.PathError{Op: "rename", Path: from, Err: fs.ErrNotExist}
	}
	if !s.dirExists(path.Dir(to)) {
		return &fs.PathError{Op: "rename", Path: to, Err: fs.ErrNotExist}
	}
	if s.Dirs[to] {
		if !s.Dirs[from] {
			return fmt.Errorf("rename %s: %s is a directory", from, to)
		}
		for _, m := range []map[string]bool{s.Dirs, keys(s.Files), keys(s.Links)} {
			for p := range m {
				if strings.HasPrefix(p, to+"/") {
					return fmt.Errorf("rename %s: directory %s not empty", from, to)
				}
			}
		}
	}
	delete(s.Files, to)
	delete(s.Links, to)
	delete(s.Times, to)
	move := func(p string) (string, bool) {
		if p == from {
			return to, true
		}
		if strings.HasPrefix(p, from+"/") {
			return to + p[len(from):], true
		}
		return "", false
	}
	for p, b := range s.Files {
		if n, ok := move(p); ok {
			delete(s.Files, p)
			s.Files[n] = b
			s.Times[n] = s.Times[p]
			delete(s.Times, p)
		}
	}
	for p, t := range s.Links {
		if n, ok := move(p); ok {
			delete(s.Links, p)
			s.Links[n] = t
		}
	}
	for p := range s.Dirs {
		if n, ok := move(p); ok {
			delete(s.Dirs, p)
			s.Dirs[n] = true
		}
	}
	return nil
}

func keys[V any](m map[string]V) map[string]bool {
	out := make(map[string]bool, len(m))
	for k := range m {
		out[k] = true
	}
	return out
}
