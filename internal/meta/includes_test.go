package meta

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/rasalas/hoist/internal/private"
)

const (
	sumA = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	sumB = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
)

func TestTreeHashesFollowChanges(t *testing.T) {
	base := map[string]string{"vendor/a/x.php": sumA, "vendor/a/y.php": sumB, "vendor/b/z.php": sumA, "dist/app.js": sumB}
	h := TreeHashes(base)
	for _, d := range []string{".", "vendor", "vendor/a", "vendor/b", "dist"} {
		if len(h[d]) != 64 {
			t.Errorf("no tree hash for %s: %v", d, h)
		}
	}
	changed := map[string]string{}
	for k, v := range base {
		changed[k] = v
	}
	changed["vendor/a/y.php"] = sumA
	h2 := TreeHashes(changed)
	for d, same := range map[string]bool{".": false, "vendor": false, "vendor/a": false, "vendor/b": true, "dist": true} {
		if (h[d] == h2[d]) != same {
			t.Errorf("%s: equal=%v, want %v", d, h[d] == h2[d], same)
		}
	}
	// Moving a file changes the hash even with the same content.
	moved := map[string]string{"vendor/a/x.php": sumA, "vendor/a/w.php": sumB, "vendor/b/z.php": sumA, "dist/app.js": sumB}
	if TreeHashes(moved)["vendor/a"] == h["vendor/a"] {
		t.Error("a renamed file must change its folder's hash")
	}
}

func TestIncludesRoundTrip(t *testing.T) {
	m := NewIncludes()
	m.Files["vendor/a.php"] = IncludeEntry{SHA256: sumA, Size: 3, ModTime: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}
	back, err := ParseIncludes(m.Encode())
	if err != nil || back.Files["vendor/a.php"] != m.Files["vendor/a.php"] || back.Dirs["vendor"] == "" {
		t.Fatalf("round trip %+v %v", back, err)
	}
	for name, in := range map[string]string{
		"not json":   `x`,
		"no schema":  `{"files":{}}`,
		"future":     `{"schema":99,"files":{}}`,
		"absolute":   `{"schema":1,"files":{"/etc/passwd":{"sha256":"` + sumA + `","size":1}}}`,
		"escapes":    `{"schema":1,"files":{"../x":{"sha256":"` + sumA + `","size":1}}}`,
		"reserved":   `{"schema":1,"files":{".hoist/deployed.json":{"sha256":"` + sumA + `","size":1}}}`,
		"bad sha256": `{"schema":1,"files":{"a":{"sha256":"xyz","size":1}}}`,
	} {
		if _, err := ParseIncludes([]byte(in)); err == nil {
			t.Errorf("%s: expected an error", name)
		}
	}
	// Stored tree hashes are not trusted.
	forged := strings.Replace(string(m.Encode()), `"vendor": "`, `"vendor": "0`, 1)
	if back, _ := ParseIncludes([]byte(forged)); back.Dirs["vendor"] != m.Dirs["vendor"] {
		t.Error("tree hashes must be recomputed when read")
	}
}

func TestHashCacheSkipsUnchangedFiles(t *testing.T) {
	dir := t.TempDir()
	f := filepath.Join(dir, "a.txt")
	if err := os.WriteFile(f, []byte("one"), 0o644); err != nil {
		t.Fatal(err)
	}
	cacheDir := filepath.Join(dir, ".hoist", "cache")
	c := OpenHashCache(cacheDir)
	c.now = func() time.Time { return time.Now().Add(time.Hour) }
	_, s1, err := c.Sum("a.txt", f)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Save(); err != nil {
		t.Fatal(err)
	}
	if err := private.Check(cacheDir); err != nil {
		t.Fatalf("cache folder: %v", err)
	}
	if b, _ := os.ReadFile(filepath.Join(cacheDir, ".gitignore")); string(b) != "*\n" {
		t.Errorf("cache .gitignore = %q", b)
	}

	// A cached entry is trusted while size and time match: prove it by
	// poisoning the stored hash.
	c2 := OpenHashCache(cacheDir)
	e := c2.entries["a.txt"]
	e.SHA256 = sumA
	c2.entries["a.txt"] = e
	if _, s, _ := c2.Sum("a.txt", f); hexOf(s) != sumA {
		t.Errorf("cache not used: %x", s)
	}
	// A changed file is hashed again.
	later := time.Now().Add(-time.Hour)
	if err := os.WriteFile(f, []byte("two!"), 0o644); err != nil {
		t.Fatal(err)
	}
	_ = os.Chtimes(f, later, later)
	if _, s, _ := c2.Sum("a.txt", f); s == s1 || hexOf(s) == sumA {
		t.Error("a changed file must be hashed again")
	}

	// Files written within the racy window are not cached.
	c3 := OpenHashCache(t.TempDir())
	if _, _, err := c3.Sum("a.txt", f); err != nil || len(c3.entries) != 1 {
		t.Fatalf("old file not cached: %v", c3.entries)
	}
	g := filepath.Join(dir, "fresh.txt")
	_ = os.WriteFile(g, []byte("x"), 0o644)
	if _, _, _ = c3.Sum("fresh.txt", g); len(c3.entries) != 1 {
		t.Error("a file modified just now must not be cached")
	}
}

func hexOf(b [32]byte) string {
	const digits = "0123456789abcdef"
	out := make([]byte, 64)
	for i, v := range b {
		out[2*i], out[2*i+1] = digits[v>>4], digits[v&15]
	}
	return string(out)
}
