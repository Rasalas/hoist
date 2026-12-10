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

// Redial opens a fresh session with the credentials of the first one.
type Redial func(ctx context.Context) (Client, error)

// Reconnecting wraps c so that read-only calls (List, Stat, Download) redial once
// when the server dropped an idle session. Writes are never retried.
func Reconnecting(c Client, redial Redial) Client {
	return &reconnecting{Client: c, redial: redial}
}

type reconnecting struct {
	Client
	mu     sync.Mutex
	redial Redial
}

func (r *reconnecting) current() Client {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.Client
}

func (r *reconnecting) reconnect(stale Client) (Client, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.Client != stale { // another call already reconnected
		return r.Client, nil
	}
	_ = stale.Close()
	nc, err := r.redial(context.Background())
	if err != nil {
		return nil, err
	}
	r.Client = nc
	return nc, nil
}

func (r *reconnecting) List(dir string) ([]Entry, error) {
	c := r.current()
	es, err := c.List(dir)
	if err == nil || !IsConnLost(err) {
		return es, err
	}
	if c, err = r.reconnect(c); err != nil {
		return nil, err
	}
	return c.List(dir)
}

func (r *reconnecting) Stat(p string) (Entry, error) {
	c := r.current()
	e, err := c.Stat(p)
	if err == nil || !IsConnLost(err) {
		return e, err
	}
	if c, err = r.reconnect(c); err != nil {
		return Entry{}, err
	}
	return c.Stat(p)
}

func (r *reconnecting) Download(p string, w io.Writer, limit int64) error {
	c := r.current()
	cw := &countingWriter{w: w}
	err := c.Download(p, cw, limit)
	if err == nil || !IsConnLost(err) || cw.n > 0 {
		return err
	}
	if c, err = r.reconnect(c); err != nil {
		return err
	}
	return c.Download(p, w, limit)
}

func (r *reconnecting) Security() string { return r.current().Security() }
func (r *reconnecting) Plaintext() bool  { return r.current().Plaintext() }
func (r *reconnecting) Close() error     { return r.current().Close() }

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

// Home is the login directory of the wrapped client.
func (r *reconnecting) Home() string { return Home(r.Client) }
