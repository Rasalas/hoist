package remote

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"sort"
	"strings"

	"golang.org/x/crypto/ssh"
)

// ShellClient is a Client that also runs commands and manages symlinks:
// protocol ssh.
type ShellClient interface {
	Client
	// Exec runs cmd through the login shell. A command that ran and failed
	// returns its exit code and a nil error; err means it could not run.
	Exec(ctx context.Context, cmd string, o ExecOptions) (int, error)
	// Symlink creates link pointing at target (stored as given, so relative targets stay relative).
	Symlink(ctx context.Context, target, link string) error
	ReadLink(ctx context.Context, p string) (string, error)
	// PosixRename moves from to to, atomically replacing to, also when it is a symlink.
	PosixRename(ctx context.Context, from, to string) error
}

// ExecOptions configure one command. Env values end up on the server's
// command line, where other accounts may see them: no secrets.
type ExecOptions struct {
	Dir    string
	Env    map[string]string
	Stdin  io.Reader
	Stdout io.Writer
	Stderr io.Writer
}

// Wrapper is a Client that wraps another; AsShell looks through it.
type Wrapper interface {
	Unwrap() Client
}

// AsShell returns c as a ShellClient when its session runs commands,
// looking through Reconnecting and Wrappers.
func AsShell(c Client) (ShellClient, bool) {
	if w, ok := c.(Wrapper); ok {
		return AsShell(w.Unwrap())
	}
	switch v := c.(type) {
	case *reconnecting:
		if _, ok := v.current().(ShellClient); ok {
			return reconnectingShell{v}, true
		}
		return nil, false
	case ShellClient:
		return v, true
	}
	return nil, false
}

// ShellQuote quotes s as one word for a POSIX shell.
func ShellQuote(s string) string {
	if s != "" && strings.IndexFunc(s, func(r rune) bool {
		return !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("-_./=:@%+,", r))
	}) < 0 {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// commandLine prefixes cmd with the working directory and environment.
func commandLine(cmd string, o ExecOptions) string {
	var b strings.Builder
	if o.Dir != "" {
		b.WriteString("cd " + ShellQuote(o.Dir) + " && ")
	}
	keys := make([]string, 0, len(o.Env))
	for k := range o.Env {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		b.WriteString("export " + k + "=" + ShellQuote(o.Env[k]) + "; ")
	}
	b.WriteString(cmd)
	return b.String()
}

// runSession runs one command in a new session of c.
func runSession(ctx context.Context, c *ssh.Client, cmd string, o ExecOptions) (int, error) {
	if err := ctx.Err(); err != nil {
		return -1, err
	}
	s, err := c.NewSession()
	if err != nil {
		return -1, err
	}
	defer s.Close()
	s.Stdin, s.Stdout, s.Stderr = o.Stdin, o.Stdout, o.Stderr
	if s.Stdout == nil {
		s.Stdout = io.Discard
	}
	if s.Stderr == nil {
		s.Stderr = io.Discard
	}
	done := make(chan error, 1)
	go func() { done <- s.Run(commandLine(cmd, o)) }()
	select {
	case err = <-done:
	case <-ctx.Done():
		_ = s.Signal(ssh.SIGKILL)
		_ = s.Close()
		return -1, ctx.Err()
	}
	var ee *ssh.ExitError
	if errors.As(err, &ee) {
		return ee.ExitStatus(), nil
	}
	if err != nil {
		return -1, err
	}
	return 0, nil
}

// shellClient is protocol ssh: SFTP for files, exec sessions for commands,
// both over one connection.
type shellClient struct{ *sftpClient }

func (c *shellClient) Security() string { return "SSH" }

func (c *shellClient) Exec(ctx context.Context, cmd string, o ExecOptions) (int, error) {
	return runSession(ctx, c.ssh, cmd, o)
}

func (c *shellClient) Symlink(ctx context.Context, target, link string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.sftp.Symlink(target, link)
}

func (c *shellClient) ReadLink(ctx context.Context, p string) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	t, err := c.sftp.ReadLink(p)
	if errors.Is(err, os.ErrNotExist) {
		return "", &fs.PathError{Op: "readlink", Path: p, Err: fs.ErrNotExist}
	}
	return t, err
}

func (c *shellClient) PosixRename(ctx context.Context, from, to string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.sftp.PosixRename(from, to)
}

// reconnectingShell forwards the shell calls to the current session. Only
// ReadLink redials; commands and changes are never repeated.
type reconnectingShell struct{ *reconnecting }

func (r reconnectingShell) shell() ShellClient { return r.current().(ShellClient) }

func (r reconnectingShell) Exec(ctx context.Context, cmd string, o ExecOptions) (int, error) {
	return r.shell().Exec(ctx, cmd, o)
}

func (r reconnectingShell) Symlink(ctx context.Context, target, link string) error {
	return r.shell().Symlink(ctx, target, link)
}

func (r reconnectingShell) PosixRename(ctx context.Context, from, to string) error {
	return r.shell().PosixRename(ctx, from, to)
}

func (r reconnectingShell) ReadLink(ctx context.Context, p string) (string, error) {
	c := r.current()
	t, err := c.(ShellClient).ReadLink(ctx, p)
	if err == nil || !IsConnLost(err) || ctx.Err() != nil {
		return t, err
	}
	if c, err = r.reconnect(ctx, c); err != nil {
		return "", err
	}
	sc, ok := c.(ShellClient)
	if !ok {
		return "", errors.New("reconnected session runs no commands")
	}
	return sc.ReadLink(ctx, p)
}
