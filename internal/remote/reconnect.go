package remote

import (
	"context"
	"errors"
	"io"
	"net"
	"net/textproto"
	"strings"
	"sync"
	"syscall"

	"github.com/pkg/sftp"
)

// Dialer opens a fresh, logged-in session to the same endpoint.
type Dialer interface {
	Dial(ctx context.Context) (Client, error)
}

// DialFunc adapts a function to Dialer.
type DialFunc func(ctx context.Context) (Client, error)

// Dial calls f.
func (f DialFunc) Dial(ctx context.Context) (Client, error) { return f(ctx) }

// Redialer is a client that can replace its session after a lost connection.
type Redialer interface {
	// Reconnect closes the current session and dials a fresh one.
	Reconnect(ctx context.Context) error
}

// Reconnecting wraps c so that read-only calls (List, Stat, Download) redial once
// when the server dropped an idle session. Writes are never retried; callers
// that know a write is safe to repeat reconnect through Redialer.
func Reconnecting(c Client, d Dialer) Client {
	return &reconnecting{c: c, d: d}
}

// reconnecting forwards every call to the current session; mu guards the swap.
type reconnecting struct {
	mu sync.Mutex
	c  Client
	d  Dialer
}

func (r *reconnecting) current() Client {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.c
}

func (r *reconnecting) reconnect(ctx context.Context, stale Client) (Client, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.c != stale { // another call already reconnected
		return r.c, nil
	}
	_ = stale.Close()
	nc, err := r.d.Dial(ctx)
	if err != nil {
		return nil, err
	}
	r.c = nc
	return nc, nil
}

// Reconnect replaces the current session with a fresh one.
func (r *reconnecting) Reconnect(ctx context.Context) error {
	_, err := r.reconnect(ctx, r.current())
	return err
}

func (r *reconnecting) List(ctx context.Context, dir string) (es []Entry, err error) {
	defer func() { err = Interrupted(ctx, err) }()
	c := r.current()
	es, err = c.List(ctx, dir)
	if err == nil || !IsConnLost(err) || ctx.Err() != nil {
		return es, err
	}
	if c, err = r.reconnect(ctx, c); err != nil {
		return nil, err
	}
	return c.List(ctx, dir)
}

func (r *reconnecting) Stat(ctx context.Context, p string) (e Entry, err error) {
	defer func() { err = Interrupted(ctx, err) }()
	c := r.current()
	e, err = c.Stat(ctx, p)
	if err == nil || !IsConnLost(err) || ctx.Err() != nil {
		return e, err
	}
	if c, err = r.reconnect(ctx, c); err != nil {
		return Entry{}, err
	}
	return c.Stat(ctx, p)
}

func (r *reconnecting) Download(ctx context.Context, p string, w io.Writer, limit int64) (err error) {
	defer func() { err = Interrupted(ctx, err) }()
	c := r.current()
	cw := &countingWriter{w: w}
	err = c.Download(ctx, p, cw, limit)
	if err == nil || !IsConnLost(err) || cw.n > 0 || ctx.Err() != nil {
		return err
	}
	if c, err = r.reconnect(ctx, c); err != nil {
		return err
	}
	return c.Download(ctx, p, w, limit)
}

func (r *reconnecting) MkdirAll(ctx context.Context, dir string) error {
	return Interrupted(ctx, r.current().MkdirAll(ctx, dir))
}

func (r *reconnecting) Upload(ctx context.Context, rd io.Reader, p string) error {
	return Interrupted(ctx, r.current().Upload(ctx, rd, p))
}

func (r *reconnecting) Remove(ctx context.Context, p string) error {
	return Interrupted(ctx, r.current().Remove(ctx, p))
}

func (r *reconnecting) Rename(ctx context.Context, from, to string) error {
	return Interrupted(ctx, r.current().Rename(ctx, from, to))
}

func (r *reconnecting) RemoveDir(ctx context.Context, dir string) error {
	return Interrupted(ctx, r.current().RemoveDir(ctx, dir))
}

func (r *reconnecting) Security() string { return r.current().Security() }
func (r *reconnecting) Plaintext() bool  { return r.current().Plaintext() }
func (r *reconnecting) Close() error     { return r.current().Close() }

// Home is the login directory of the current session.
func (r *reconnecting) Home() string { return Home(r.current()) }

// Interrupted marks err as caused by ctx when ctx ended during the call: a
// connection closed by ctrl+c otherwise reports only EOF or a closed socket.
func Interrupted(ctx context.Context, err error) error {
	cerr := ctx.Err()
	if err == nil || cerr == nil || errors.Is(err, cerr) {
		return err
	}
	return &interrupted{err: err, cause: cerr}
}

type interrupted struct{ err, cause error }

func (e *interrupted) Error() string   { return e.cause.Error() }
func (e *interrupted) Unwrap() []error { return []error{e.err, e.cause} }

type countingWriter struct {
	w io.Writer
	n int64
}

func (c *countingWriter) Write(p []byte) (int, error) {
	n, err := c.w.Write(p)
	c.n += int64(n)
	return n, err
}

// IsConnLost reports whether err means the session is gone, e.g. after an
// idle timeout (FTP 421, closed socket, lost SSH connection).
func IsConnLost(err error) bool {
	if err == nil {
		return false
	}
	var te *textproto.Error
	if errors.As(err, &te) {
		return te.Code == 421
	}
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, net.ErrClosed) ||
		errors.Is(err, syscall.EPIPE) || errors.Is(err, syscall.ECONNRESET) || errors.Is(err, sftp.ErrSSHFxConnectionLost) {
		return true
	}
	m := strings.ToLower(err.Error())
	for _, s := range []string{"use of closed network connection", "connection reset", "broken pipe", "connection lost", "421 "} {
		if strings.Contains(m, s) {
			return true
		}
	}
	return false
}
