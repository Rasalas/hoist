package update_test

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/rasalas/hoist/internal/update"
	"github.com/rasalas/hoist/internal/update/updatetest"
)

func TestNewer(t *testing.T) {
	for _, c := range []struct {
		a, b string
		want bool
	}{
		{"0.2.0", "0.1.9", true},
		{"0.10.0", "0.9.0", true},
		{"v1.0.0", "0.99.0", true},
		{"0.1.0", "0.1.0", false},
		{"0.1.0", "0.2.0", false},
		{"0.2.0", "0.2.0-rc.1", true},
		{"0.2.0-rc.2", "0.2.0-rc.1", true},
		{"0.2.0-rc.1", "0.2.0", false},
	} {
		if got := update.Newer(c.a, c.b); got != c.want {
			t.Errorf("Newer(%q, %q) = %v", c.a, c.b, got)
		}
	}
}

func TestArchiveName(t *testing.T) {
	if got := update.ArchiveName("0.1.0", "linux", "arm64"); got != "hoist_0.1.0_linux_arm64.tar.gz" {
		t.Error(got)
	}
	if got := update.ArchiveName("0.1.0", "windows", "amd64"); got != "hoist_0.1.0_windows_amd64.zip" {
		t.Error(got)
	}
}

func TestLatestAndBinary(t *testing.T) {
	gh := updatetest.New(t)
	gh.Latest = "v0.2.0"
	for _, goos := range []string{"linux", "windows"} {
		gh.Release(t, "0.2.0", goos, "amd64", []byte("new hoist for "+goos))
	}
	c := update.New(gh.Client())
	v, err := c.Latest(context.Background())
	if err != nil || v != "0.2.0" {
		t.Fatalf("Latest = %q, %v", v, err)
	}
	for _, goos := range []string{"linux", "windows"} {
		bin, err := c.Binary(context.Background(), "0.2.0", goos, "amd64")
		if err != nil || string(bin) != "new hoist for "+goos {
			t.Fatalf("%s: %q, %v", goos, bin, err)
		}
	}
	if _, err := c.Binary(context.Background(), "0.2.0", "darwin", "arm64"); err == nil || !strings.Contains(err.Error(), "lists no hoist_0.2.0_darwin_arm64.tar.gz") {
		t.Errorf("missing platform: %v", err)
	}
	if _, err := c.Binary(context.Background(), "9.9.9", "linux", "amd64"); err == nil || !strings.Contains(err.Error(), "no checksums.txt") {
		t.Errorf("missing release: %v", err)
	}
}

func TestBinaryRefusesAChecksumMismatch(t *testing.T) {
	gh := updatetest.New(t)
	gh.Release(t, "0.2.0", "linux", "amd64", []byte("good"))
	gh.Files["v0.2.0/"+update.ArchiveName("0.2.0", "linux", "amd64")] = updatetest.Archive(t, "linux", "0.2.0", []byte("evil"))
	_, err := update.New(gh.Client()).Binary(context.Background(), "0.2.0", "linux", "amd64")
	if err == nil || !strings.Contains(err.Error(), "does not match its checksum") {
		t.Fatalf("err = %v", err)
	}
}

func TestLatestSaysWhenTheRateLimitIsUsedUp(t *testing.T) {
	gh := updatetest.New(t)
	gh.SetHandler(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-RateLimit-Remaining", "0")
		w.Header().Set("X-RateLimit-Reset", "1700000000")
		w.WriteHeader(http.StatusForbidden)
	})
	_, err := update.New(gh.Client()).Latest(context.Background())
	if !errors.Is(err, update.ErrRateLimited) || !strings.Contains(err.Error(), "--version") {
		t.Fatalf("err = %v", err)
	}
}

func TestRedirectsMustStayOnHTTPS(t *testing.T) {
	gh := updatetest.New(t)
	gh.SetHandler(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "http://objects.example.invalid/hoist.tar.gz", http.StatusFound)
	})
	_, err := update.New(gh.Client()).Binary(context.Background(), "0.2.0", "linux", "amd64")
	if err == nil || !strings.Contains(err.Error(), "not HTTPS") {
		t.Fatalf("err = %v", err)
	}
}

func TestReplace(t *testing.T) {
	for _, goos := range []string{"linux", "windows"} {
		t.Run(goos, func(t *testing.T) {
			dir := t.TempDir()
			exe := filepath.Join(dir, "hoist")
			os.WriteFile(exe, []byte("old"), 0o755)
			if err := update.Replace(exe, []byte("new"), goos); err != nil {
				t.Fatal(err)
			}
			if b, _ := os.ReadFile(exe); string(b) != "new" {
				t.Errorf("exe = %q", b)
			}
			entries, _ := os.ReadDir(dir)
			var names []string
			for _, e := range entries {
				names = append(names, e.Name())
			}
			want := "hoist"
			if goos == "windows" {
				want = "hoist hoist.old"
			}
			if got := strings.Join(names, " "); got != want {
				t.Errorf("folder holds %q, want %q", got, want)
			}
			update.CleanOld(exe)
			if _, err := os.Stat(exe + ".old"); !os.IsNotExist(err) {
				t.Error("hoist.old is left")
			}
		})
	}
}

func TestReplaceInAReadOnlyFolder(t *testing.T) {
	if runtime.GOOS == "windows" || os.Getuid() == 0 {
		t.Skip("folder permissions do not stop this user")
	}
	dir := t.TempDir()
	exe := filepath.Join(dir, "hoist")
	os.WriteFile(exe, []byte("old"), 0o755)
	os.Chmod(dir, 0o555)
	t.Cleanup(func() { os.Chmod(dir, 0o755) })
	if err := update.Writable(exe); !errors.Is(err, update.ErrNotWritable) {
		t.Errorf("Writable = %v", err)
	}
	if err := update.Replace(exe, []byte("new"), runtime.GOOS); !errors.Is(err, update.ErrNotWritable) {
		t.Errorf("Replace = %v", err)
	}
}
