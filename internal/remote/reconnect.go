package remote

import (
	"context"
	"errors"
	"io"
	"net"
	"net/textproto"
	"os"
	"strings"
	"sync"
	"syscall"
	"time"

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

// AsRedialer returns c as a Redialer, looking through Wrappers.
func AsRedialer(c Client) (Redialer, bool) {
	for {
		if rd, ok := c.(Redialer); ok {
			return rd, true
		}
		w, ok := c.(Wrapper)
		if !ok {
			return nil, false
		}
		c = w.Unwrap()
	}
}

// ReadRetryDelays are the waits before each new attempt of a read-only
// call after a transient network error.
var ReadRetryDelays = []time.Duration{time.Second, 3 * time.Second, 8 * time.Second}

// Reconnecting wraps c so that read-only calls (List, Stat, Download) are
// tried again after a transient network error (see Transient), up to
// len(ReadRetryDelays) more times with growing waits, on a fresh session
// unless the control connection still answers. Writes are never retried;
// callers that know a write is safe to repeat reconnect through Redialer.
// A failure that stays is a *NetError.
func Reconnecting(c Client, d Dialer) Client {
	return &reconnecting{c: c, d: d, delays: ReadRetryDelays}
}

// reconnecting forwards every call to the current session; mu guards the swap.
type reconnecting struct {
	mu     sync.Mutex
	c      Client
	d      Dialer
	delays []time.Duration
}

// SetRetryDelays replaces the waits between read attempts (tests).
func SetRetryDelays(c Client, delays []time.Duration) {
	if r, ok := c.(*reconnecting); ok {
		r.delays = delays
	} else if w, ok := c.(Wrapper); ok {
		SetRetryDelays(w.Unwrap(), delays)
	}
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

// read runs a read-only call and retries it as Reconnecting describes. again
// reports whether the call may run once more (a download that wrote part of
// the file cannot, unless its writer can start over).
func (r *reconnecting) read(ctx context.Context, op, p string, call func(Client) error, again func() bool) error {
	c := r.current()
	err := call(c)
	for attempt := 0; ; attempt++ {
		if err == nil || ctx.Err() != nil {
			return Interrupted(ctx, err)
		}
		if !Transient(err) {
			return err
		}
		if attempt >= len(r.delays) || !again() {
			return &NetError{Op: op, Path: p, Attempts: attempt + 1, Err: err}
		}
		if !sleep(ctx, r.delays[attempt]) {
			return Interrupted(ctx, err)
		}
		if !dataConn(err) {
			nc, derr := r.reconnect(ctx, c)
			if derr != nil {
				if ctx.Err() != nil || !Transient(derr) {
					return Interrupted(ctx, derr)
				}
				err = derr
				continue
			}
			c = nc
		}
		err = call(c)
	}
}

// sleep waits d and reports false when ctx ended first.
func sleep(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

func (r *reconnecting) List(ctx context.Context, dir string) (es []Entry, err error) {
	err = r.read(ctx, "list", dir, func(c Client) (err error) { es, err = c.List(ctx, dir); return err }, always)
	return es, err
}

func (r *reconnecting) Stat(ctx context.Context, p string) (e Entry, err error) {
	err = r.read(ctx, "stat", p, func(c Client) (err error) { e, err = c.Stat(ctx, p); return err }, always)
	return e, err
}

func (r *reconnecting) Download(ctx context.Context, p string, w io.Writer, limit int64) error {
	cw := &countingWriter{w: w}
	return r.read(ctx, "download", p, func(c Client) error { return c.Download(ctx, p, cw, limit) }, func() bool {
		if cw.n == 0 {
			return true
		}
		if restart(w) {
			cw.n = 0
			return true
		}
		return false
	})
}

func always() bool { return true }

// restart empties w for a new attempt: a hash or buffer resets, a file is
// truncated. It reports false for writers that cannot start over.
func restart(w io.Writer) bool {
	switch w := w.(type) {
	case interface{ Reset() }:
		w.Reset()
		return true
	case *os.File:
		if _, err := w.Seek(0, io.SeekStart); err != nil {
			return false
		}
		return w.Truncate(0) == nil
	}
	return false
}

// write runs a write once; a transient failure becomes a *NetError.
func write(ctx context.Context, op, p string, err error) error {
	if err == nil || ctx.Err() != nil || !Transient(err) {
		return Interrupted(ctx, err)
	}
	return &NetError{Op: op, Path: p, Attempts: 1, Err: err}
}

func (r *reconnecting) MkdirAll(ctx context.Context, dir string) error {
	return write(ctx, "mkdir", dir, r.current().MkdirAll(ctx, dir))
}

func (r *reconnecting) Upload(ctx context.Context, rd io.Reader, p string) error {
	return write(ctx, "upload", p, r.current().Upload(ctx, rd, p))
}

func (r *reconnecting) Remove(ctx context.Context, p string) error {
	return write(ctx, "remove", p, r.current().Remove(ctx, p))
}

func (r *reconnecting) Rename(ctx context.Context, from, to string) error {
	return write(ctx, "rename", from, r.current().Rename(ctx, from, to))
}

func (r *reconnecting) RemoveDir(ctx context.Context, dir string) error {
	return write(ctx, "rmdir", dir, r.current().RemoveDir(ctx, dir))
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
