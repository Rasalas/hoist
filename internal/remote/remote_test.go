package remote

import (
	"errors"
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
