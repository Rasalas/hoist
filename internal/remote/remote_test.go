package remote

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/textproto"
	"path"
	"strings"
	"sync"
	"testing"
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
	} {
		got, ok := Rel(c.root, c.p)
		if got != c.want || ok != c.ok {
			t.Errorf("Rel(%q, %q) = %q, %v", c.root, c.p, got, ok)
		}
	}
}

func TestTempNameStaysInDirectoryAndIsHidden(t *testing.T) {
	n := tempName("/www/css/app.css")
	if !strings.HasPrefix(n, "/www/css/.app.css.hoist-") || !strings.HasSuffix(n, ".tmp") {
		t.Errorf("tempName = %q", n)
	}
}

// fakeFS records renames and can refuse to overwrite, like some FTP servers.
type fakeFS struct {
	files        map[string]string
	noOverwrite  bool
	failRenameTo string
}

func (f *fakeFS) rename(from, to string) error {
	if _, exists := f.files[to]; exists && f.noOverwrite {
		return errors.New("550 file exists")
	}
	if to == f.failRenameTo && strings.Contains(from, ".hoist-") && !strings.HasSuffix(from, ".bak") {
		return errors.New("550 denied")
	}
	f.files[to] = f.files[from]
	delete(f.files, from)
	return nil
}

func (f *fakeFS) remove(p string) error { delete(f.files, p); return nil }

func TestReplace(t *testing.T) {
	f := &fakeFS{files: map[string]string{"a": "old", "tmp": "new"}, noOverwrite: true}
	if err := replace(f.rename, f.remove, "tmp", "a"); err != nil {
		t.Fatal(err)
	}
	if f.files["a"] != "new" || len(f.files) != 1 {
		t.Errorf("files = %v", f.files)
	}
}

func TestReplaceRestoresOldFileOnFailure(t *testing.T) {
	f := &fakeFS{files: map[string]string{"a": "old", "x.hoist-1.tmp": "new"}, noOverwrite: true, failRenameTo: "a"}
	if err := replace(f.rename, f.remove, "x.hoist-1.tmp", "a"); err == nil {
		t.Fatal("expected error")
	}
	if f.files["a"] != "old" || len(f.files) != 1 {
		t.Errorf("old file not restored or temp left: %v", f.files)
	}
}

func TestLeftoverNames(t *testing.T) {
	for name, want := range map[string]bool{
		path.Base(TempName("/www/app.css", "0a1b2c3d")):          true,
		path.Base(TempName("/www/app.css", "0a1b2c3d")) + ".bak": true,
		".app.css.hoist-zz.tmp":                                  false,
		"app.css.hoist-0a1b2c3d.tmp":                             false,
		"app.css":                                                false,
	} {
		if IsLeftover(name) != want {
			t.Errorf("IsLeftover(%q) != %v", name, want)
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
func (remotetestless) Upload(context.Context, io.Reader, string, bool) error    { return nil }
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

func (f *flaky) Upload(context.Context, io.Reader, string, bool) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.ups++
	return nil
}

func TestReconnectingRetriesReadsOnce(t *testing.T) {
	dials := 0
	first := &flaky{fails: 1}
	c := Reconnecting(first, DialFunc(func(context.Context) (Client, error) {
		dials++
		return &flaky{}, nil
	}))
	es, err := c.List(context.Background(), "/")
	if err != nil || len(es) != 1 || dials != 1 {
		t.Fatalf("List = %v, %v after %d dials", es, err, dials)
	}
	// A non-connection error is returned as is.
	if IsConnLost(errors.New("550 permission denied")) || !IsConnLost(io.EOF) || !IsConnLost(fmt.Errorf("x: %w", net.ErrClosed)) {
		t.Error("IsConnLost classification")
	}
}

type ctxKey struct{}

func TestReconnectingRedialsWithTheCallersContext(t *testing.T) {
	ctx := context.WithValue(context.Background(), ctxKey{}, "caller")
	var got any
	c := Reconnecting(&flaky{fails: 1}, DialFunc(func(ctx context.Context) (Client, error) {
		got = ctx.Value(ctxKey{})
		return &flaky{}, nil
	}))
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
	c := Reconnecting(&flaky{fails: 1 << 30}, DialFunc(func(context.Context) (Client, error) { return &flaky{fails: 1}, nil }))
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
				_ = c.Upload(ctx, strings.NewReader("x"), "/f", false)
				_ = c.MkdirAll(ctx, "/d")
				_ = c.Remove(ctx, "/f")
				_ = c.Rename(ctx, "/a", "/b")
				_ = c.Security()
			}
		}()
	}
	wg.Wait()
}
