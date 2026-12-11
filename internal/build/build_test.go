package build

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/rasalas/hoist/internal/gitdiff"
)

func gitRepo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	run := func(args ...string) {
		cmd := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=t", "-c", "user.email=t@example.invalid"}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	run("init", "-q")
	os.MkdirAll(filepath.Join(dir, "bin"), 0o755)
	os.WriteFile(filepath.Join(dir, "index.php"), []byte("v1"), 0o644)
	os.WriteFile(filepath.Join(dir, "bin", "run"), []byte("#!/bin/sh\n"), 0o755)
	run("add", ".")
	run("commit", "-qm", "one")
	return dir
}

func TestCheckoutOverlayAndCaches(t *testing.T) {
	repoDir := gitRepo(t)
	repo, err := gitdiff.Open(repoDir)
	if err != nil {
		t.Fatal(err)
	}
	cache := t.TempDir()
	// A work folder a killed run left a day ago goes away.
	old, _ := Open(cache, repo.Root, "old", time.Now())
	past := time.Now().Add(-48 * time.Hour)
	os.Chtimes(old.Root, past, past)

	w, err := Checkout(context.Background(), cache, repo.Root, "run1", "HEAD", time.Now(), repo.Archive)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(old.Root); !os.IsNotExist(err) {
		t.Errorf("stale work folder kept: %v", err)
	}
	if b, _ := os.ReadFile(filepath.Join(w.Root, "index.php")); string(b) != "v1" {
		t.Errorf("index.php = %q", b)
	}
	// Windows has no exec bit; release tars take it from git there (execBits in app).
	if fi, _ := os.Stat(filepath.Join(w.Root, "bin", "run")); runtime.GOOS != "windows" && (fi == nil || fi.Mode().Perm()&0o100 == 0) {
		t.Errorf("bin/run lost its mode: %v", fi)
	}

	// The working tree's edits overlay the checkout; deleted files go.
	os.WriteFile(filepath.Join(repoDir, "index.php"), []byte("wip"), 0o644)
	os.WriteFile(filepath.Join(repoDir, "new.php"), []byte("new"), 0o644)
	os.Remove(filepath.Join(repoDir, "bin", "run"))
	if err := w.Overlay(repo.Root, []string{"index.php", "new.php", "bin/run"}); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(w.Root, "index.php")); string(b) != "wip" {
		t.Errorf("overlay index.php = %q", b)
	}
	if _, err := os.Stat(filepath.Join(w.Root, "bin", "run")); !os.IsNotExist(err) {
		t.Errorf("deleted file kept: %v", err)
	}

	// build.cache folders survive into the next checkout.
	os.MkdirAll(filepath.Join(w.Root, "node_modules", "x"), 0o755)
	os.WriteFile(filepath.Join(w.Root, "node_modules", "x", "a.js"), []byte("a"), 0o644)
	if err := w.SaveCaches("app", w.Root, []string{"node_modules"}); err != nil {
		t.Fatal(err)
	}
	if env := w.CacheEnv(func(k string) string { return map[string]string{"npm_config_cache": "/mine"}[k] }); env["npm_config_cache"] != "" || env["COMPOSER_CACHE_DIR"] == "" {
		t.Errorf("cache env %v", env)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	w2, err := Checkout(context.Background(), cache, repo.Root, "run2", "HEAD", time.Now(), repo.Archive)
	if err != nil {
		t.Fatal(err)
	}
	defer w2.Close()
	if err := w2.RestoreCaches("app", w2.Root, []string{"node_modules"}); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(w2.Root, "node_modules", "x", "a.js")); string(b) != "a" {
		t.Errorf("cache not restored: %q", b)
	}
	if err := w2.DropCaches("app"); err != nil {
		t.Fatal(err)
	}
	entries, _ := os.ReadDir(filepath.Join(cache, repoKey(repo.Root), "work"))
	if len(entries) != 1 {
		t.Errorf("work folders: %v", entries)
	}
}

func TestExtractRefusesEscapes(t *testing.T) {
	w := &Workspace{Root: t.TempDir()}
	pr, pw := ioPipe()
	go func() {
		tw := newTar(pw)
		tw.file("../evil", "x")
		pw.Close()
	}()
	if err := w.Extract(pr); err == nil {
		t.Error("extracted ../evil")
	}
}
