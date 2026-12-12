package gitdiff

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestVersionsListEveryContentAPathHad(t *testing.T) {
	dir := t.TempDir()
	run(t, dir, "init", "-q", "-b", "main")
	run(t, dir, "config", "core.autocrlf", "false")
	commit := func(msg string) {
		t.Helper()
		run(t, dir, "add", "-A")
		run(t, dir, "commit", "-qm", msg)
	}
	write(t, dir, "site/docs/ü a.md", "1\n")
	write(t, dir, "other/docs/a.md", "elsewhere\n")
	commit("base")
	run(t, dir, "checkout", "-qb", "side")
	write(t, dir, "site/docs/ü a.md", "side\n")
	commit("side")
	run(t, dir, "checkout", "-q", "main")
	write(t, dir, "site/docs/ü a.md", "main\n")
	write(t, dir, "site/index.php", "x")
	commit("main")
	// A merge whose result is neither side.
	run(t, dir, "merge", "-q", "--no-commit", "-s", "ours", "side")
	write(t, dir, "site/docs/ü a.md", "merged\n")
	commit("merge")
	run(t, dir, "rm", "-q", "site/docs/ü a.md")
	write(t, dir, "site/docs/b.md", "b\n")
	commit("drop")

	r, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	got, err := r.Versions([]string{"HEAD"}, "site", func(p string) bool { return strings.HasSuffix(p, ".md") })
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || len(got["site/docs/b.md"]) != 1 {
		t.Fatalf("versions %v", got)
	}
	blobs, err := r.OpenBlobs()
	if err != nil {
		t.Fatal(err)
	}
	defer blobs.Close()
	var all []string
	for _, id := range got["site/docs/ü a.md"] {
		b, err := blobs.ByID(id)
		if err != nil {
			t.Fatal(err)
		}
		all = append(all, strings.TrimSpace(string(b)))
	}
	if len(all) != 4 || all[0] != "merged" || all[3] != "1" {
		t.Errorf("contents %v, want merged first, then both sides, then 1", all)
	}

	es, err := r.Entries("HEAD")
	if err != nil {
		t.Fatal(err)
	}
	if e := es[filepath.ToSlash("site/docs/b.md")]; !e.Regular() || e.ID != got["site/docs/b.md"][0] || len(es) != 3 {
		t.Errorf("entries %v", es)
	}
}
