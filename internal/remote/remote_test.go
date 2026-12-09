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
}

// remotetestless is a minimal Client for reconnect tests.
type remotetestless struct{}

func (remotetestless) List(string) ([]Entry, error)            { return nil, nil }
func (remotetestless) MkdirAll(string) error                   { return nil }
func (remotetestless) Stat(string) (Entry, error)              { return Entry{}, nil }
func (remotetestless) Upload(io.Reader, string, bool) error    { return nil }
func (remotetestless) Download(string, io.Writer, int64) error { return nil }
func (remotetestless) Remove(string) error                     { return nil }
func (remotetestless) Rename(string, string) error             { return nil }
func (remotetestless) RemoveDir(string) error                  { return nil }
func (remotetestless) Close() error                            { return nil }
func (remotetestless) Security() string                        { return "x" }
func (remotetestless) Plaintext() bool                         { return false }
func (f *flaky) List(dir string) ([]Entry, error) {
	if f.fails > 0 {
		f.fails--
		return nil, &textproto.Error{Code: 421, Msg: "Timeout - try typing a little faster next time"}
	}
	return []Entry{{Name: "ok"}}, nil
}

func TestReconnectingRetriesReadsOnce(t *testing.T) {
	dials := 0
	first := &flaky{fails: 1}
	c := Reconnecting(first, func(context.Context) (Client, error) {
		dials++
		return &flaky{}, nil
	})
	es, err := c.List("/")
	if err != nil || len(es) != 1 || dials != 1 {
		t.Fatalf("List = %v, %v after %d dials", es, err, dials)
	}
	// A non-connection error is returned as is.
	if IsConnLost(errors.New("550 permission denied")) || !IsConnLost(io.EOF) || !IsConnLost(fmt.Errorf("x: %w", net.ErrClosed)) {
		t.Error("IsConnLost classification")
	}
}
