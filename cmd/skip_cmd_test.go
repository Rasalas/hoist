package cmd

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestSymlinksAreSkippedWithAReason(t *testing.T) {
	t.Parallel()
	dir := project(t, "staging")
	write(t, dir, "site/real.php", "r")
	symlinkOrSkip(t, "real.php", filepath.Join(dir, "site", "link.php"))
	symlinkOrSkip(t, "site", filepath.Join(dir, "alias"))
	mem := fakeServer(t, atBase())
	out, errOut, code := run(t, dir, "push", "--yes", "--json", "site", "alias")
	if code != 0 {
		t.Fatalf("code %d\n%s\n%s", code, out, errOut)
	}
	var doc struct {
		Skipped []struct{ Path, Reason string } `json:"skipped"`
	}
	if err := json.Unmarshal([]byte(out), &doc); err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, s := range doc.Skipped {
		got[s.Path] = s.Reason
	}
	if got["site/link.php"] != "symbolic link" || got["alias"] != "symbolic link" {
		t.Errorf("skipped %+v", doc.Skipped)
	}
	if _, ok := mem.Get("/www/site/link.php"); ok {
		t.Error("the symlink was uploaded")
	}
	mustGet(t, mem, "/www/site/real.php")

	plain, _, _ := run(t, dir, "push", "--yes", "site")
	if !strings.Contains(plain, "skipped site/link.php (symbolic link)") {
		t.Errorf("plain output:\n%s", plain)
	}
	porc, _, _ := run(t, dir, "status", "--porcelain", "site")
	if !strings.Contains(porc, "!\tsite/link.php\tsymbolic link") {
		t.Errorf("porcelain:\n%s", porc)
	}
}

// symlinkOrSkip skips where creating a symlink needs a privilege the test
// lacks (Windows without developer mode or an administrator).
func symlinkOrSkip(t *testing.T, target, link string) {
	t.Helper()
	if err := os.Symlink(target, link); err != nil {
		if runtime.GOOS == "windows" {
			t.Skipf("Windows refuses symlinks without the privilege to create them: %v", err)
		}
		t.Fatal(err)
	}
}

// A checkout without symlink support (Git for Windows' default) holds a
// plain file with the link's target; it is skipped like the link.
func TestSymlinkStubsAreSkipped(t *testing.T) {
	t.Parallel()
	dir := project(t, "staging")
	git(t, dir, "config", "core.symlinks", "false")
	write(t, dir, "site/real.php", "r")
	c := exec.Command("git", "hash-object", "-w", "--stdin")
	c.Dir, c.Stdin = dir, strings.NewReader("real.php")
	sha, err := c.Output()
	if err != nil {
		t.Fatal(err)
	}
	git(t, dir, "update-index", "--add", "--cacheinfo", "120000,"+strings.TrimSpace(string(sha))+",site/link.php")
	git(t, dir, "add", "site/real.php")
	git(t, dir, "commit", "-qm", "link")
	git(t, dir, "checkout", "--", "site/link.php")
	if fi, err := os.Lstat(filepath.Join(dir, "site", "link.php")); err != nil || !fi.Mode().IsRegular() {
		t.Fatalf("no stub: %v %v", fi, err)
	}
	mem := fakeServer(t, atBase())
	for _, args := range [][]string{{"push", "--yes"}, {"push", "--yes", "site"}, {"push", "--yes", "--all"}} {
		out, errOut, code := run(t, dir, args...)
		if code != 0 || !strings.Contains(out, "skipped site/link.php (symbolic link)") {
			t.Errorf("%v: code %d\n%s\n%s", args, code, out, errOut)
		}
		if _, ok := mem.Get("/www/site/link.php"); ok {
			t.Fatalf("%v uploaded the stub", args)
		}
	}
	mustGet(t, mem, "/www/site/real.php")
}

func TestPushOfPHPFilesMentionsOPcache(t *testing.T) {
	t.Parallel()
	dir := project(t, "staging")
	fakeServer(t, atBase())
	out, errOut, code := run(t, dir, "push", "--yes")
	if code != 0 || !strings.Contains(out, "OPcache") {
		t.Fatalf("code %d\n%s\n%s", code, out, errOut)
	}
}
