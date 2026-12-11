package remote

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/textproto"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestJoinAndRel(t *testing.T) {
	if got := Join("/var/www", "a/b.php"); got != "/var/www/a/b.php" {
		t.Errorf("Join abs = %q", got)
	}
	if got := Join("", "a/b.php"); got != "a/b.php" {
		t.Errorf("Join empty root = %q", got)
	}
	if got := Join("httpdocs", "/etc/app.ini"); got != "/etc/app.ini" {
		t.Errorf("Join absolute rel = %q", got)
	}
	for _, c := range []struct {
		root, p, want string
		ok            bool
	}{
		{"/var/www", "/var/www/a/b", "a/b", true},
		{"/var/www", "/var/wwwx/a", "", false},
		{"/var/www", "/var/www", "", false},
		{"httpdocs", "httpdocs/x", "x", true},
		{"", "x/y", "x/y", true},
		{"", "/x", "", false},
		{"/", "/a/b", "a/b", true},
		{"/", "/", "", false},
		{"/", "a", "", false},
	} {
		got, ok := Rel(c.root, c.p)
		if got != c.want || ok != c.ok {
			t.Errorf("Rel(%q, %q) = %q, %v", c.root, c.p, got, ok)
		}
	}
}

type flaky struct {
	remotetestless
	fails int
	mu    sync.Mutex
	ups   int
}

// remotetestless is a minimal Client for reconnect tests.
type remotetestless struct{}

func (remotetestless) List(context.Context, string) ([]Entry, error)            { return nil, nil }
func (remotetestless) MkdirAll(context.Context, string) error                   { return nil }
func (remotetestless) Stat(context.Context, string) (Entry, error)              { return Entry{}, nil }
func (remotetestless) Upload(context.Context, io.Reader, string) error          { return nil }
func (remotetestless) Download(context.Context, string, io.Writer, int64) error { return nil }
func (remotetestless) Remove(context.Context, string) error                     { return nil }
func (remotetestless) Rename(context.Context, string, string) error             { return nil }
func (remotetestless) RemoveDir(context.Context, string) error                  { return nil }
func (remotetestless) Close() error                                             { return nil }
func (remotetestless) Security() string                                         { return "x" }
func (remotetestless) Plaintext() bool                                          { return false }

func (f *flaky) List(context.Context, string) ([]Entry, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.fails > 0 {
		f.fails--
		return nil, &textproto.Error{Code: 421, Msg: "Timeout - try typing a little faster next time"}
	}
	return []Entry{{Name: "ok"}}, nil
}

func (f *flaky) Upload(context.Context, io.Reader, string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.ups++
	return nil
}

func TestReconnectingRetriesReadsOnce(t *testing.T) {
	dials := 0
	first := &flaky{fails: 1}
	c := quick(Reconnecting(first, DialFunc(func(context.Context) (Client, error) {
		dials++
		return &flaky{}, nil
	})))
	es, err := c.List(context.Background(), "/")
	if err != nil || len(es) != 1 || dials != 1 {
		t.Fatalf("List = %v, %v after %d dials", es, err, dials)
	}
	// A non-connection error is returned as is.
	if IsConnLost(errors.New("550 permission denied")) || !IsConnLost(io.EOF) || !IsConnLost(fmt.Errorf("x: %w", net.ErrClosed)) {
		t.Error("IsConnLost classification")
	}
}

// quick drops the waits between read attempts.
func quick(c Client) Client {
	SetRetryDelays(c, []time.Duration{0, 0, 0})
	return c
}

type ctxKey struct{}

func TestReconnectingRedialsWithTheCallersContext(t *testing.T) {
	ctx := context.WithValue(context.Background(), ctxKey{}, "caller")
	var got any
	c := quick(Reconnecting(&flaky{fails: 1}, DialFunc(func(ctx context.Context) (Client, error) {
		got = ctx.Value(ctxKey{})
		return &flaky{}, nil
	})))
	if _, err := c.List(ctx, "/"); err != nil || got != "caller" {
		t.Fatalf("redial saw %v, err %v", got, err)
	}
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	dialed := false
	c = Reconnecting(&flaky{fails: 1}, DialFunc(func(context.Context) (Client, error) { dialed = true; return &flaky{}, nil }))
	if _, err := c.List(cancelled, "/"); err == nil || dialed {
		t.Errorf("a cancelled call must not redial: err %v, dialed %v", err, dialed)
	}
}

// TestReconnectingSwapIsRaceFree runs writes while reads reconnect; go test -race catches unguarded access.
func TestReconnectingSwapIsRaceFree(t *testing.T) {
	c := quick(Reconnecting(&flaky{fails: 1 << 30}, DialFunc(func(context.Context) (Client, error) { return &flaky{fails: 1}, nil })))
	ctx := context.Background()
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(2)
		go func() {
			defer wg.Done()
			for j := 0; j < 200; j++ {
				_, _ = c.List(ctx, "/")
			}
		}()
		go func() {
			defer wg.Done()
			for j := 0; j < 200; j++ {
				_ = c.Upload(ctx, strings.NewReader("x"), "/f")
				_ = c.MkdirAll(ctx, "/d")
				_ = c.Remove(ctx, "/f")
				_ = c.Rename(ctx, "/a", "/b")
				_ = c.Security()
			}
		}()
	}
	wg.Wait()
}
