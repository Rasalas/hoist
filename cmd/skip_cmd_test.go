package cmd

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSymlinksAreSkippedWithAReason(t *testing.T) {
	t.Parallel()
	dir := project(t, "staging")
	write(t, dir, "site/real.php", "r")
	if err := os.Symlink("real.php", filepath.Join(dir, "site", "link.php")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("site", filepath.Join(dir, "alias")); err != nil {
		t.Fatal(err)
	}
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

func TestPushOfPHPFilesMentionsOPcache(t *testing.T) {
	t.Parallel()
	dir := project(t, "staging")
	fakeServer(t, atBase())
	out, errOut, code := run(t, dir, "push", "--yes")
	if code != 0 || !strings.Contains(out, "OPcache") {
		t.Fatalf("code %d\n%s\n%s", code, out, errOut)
	}
}
