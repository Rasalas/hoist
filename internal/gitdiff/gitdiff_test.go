package gitdiff

import (
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func run(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(),
		"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.invalid",
		"GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.invalid",
		"GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func write(t *testing.T, dir, name, content string) {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// newRepo creates a repo with main published to origin/main and a feature commit on top.
func newRepo(t *testing.T) (string, *Repo) {
	t.Helper()
	dir := t.TempDir()
	run(t, dir, "init", "-q", "-b", "main")
	write(t, dir, "keep.php", "keep")
	write(t, dir, "edit.php", "v1")
	write(t, dir, "gone.php", "bye")
	write(t, dir, "old/name.php", strings.Repeat("same content line\n", 20))
	run(t, dir, "add", "-A")
	run(t, dir, "commit", "-qm", "base")
	run(t, dir, "update-ref", "refs/remotes/origin/main", "HEAD")

	write(t, dir, "edit.php", "v2")
	write(t, dir, "new dir/ä.php", "new")
	run(t, dir, "rm", "-q", "gone.php")
	if err := os.Mkdir(filepath.Join(dir, "new"), 0o755); err != nil {
		t.Fatal(err)
	}
	run(t, dir, "mv", "old/name.php", "new/name.php")
	run(t, dir, "add", "-A")
	run(t, dir, "commit", "-qm", "change")

	r, err := Open(filepath.Join(dir, "new dir"))
	if err != nil {
		t.Fatal(err)
	}
	return dir, r
}

func TestChangesSinceDefaultBase(t *testing.T) {
	t.Parallel()
	_, r := newRepo(t)
	rg, err := r.Resolve("")
	if err != nil {
		t.Fatal(err)
	}
	if rg.BaseRef != "origin/main" || rg.Commits != 1 {
		t.Fatalf("range = %+v", rg)
	}
	got, err := r.Changes(rg, false)
	if err != nil {
		t.Fatal(err)
	}
	want := []Change{
		{Kind: Modified, Path: "edit.php"},
		{Kind: Deleted, Path: "gone.php"},
		{Kind: Added, Path: "new dir/ä.php"},
		{Kind: Renamed, Path: "new/name.php", OldPath: "old/name.php"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got  %+v\nwant %+v", got, want)
	}
}

func TestUncommittedOnlyWithFlag(t *testing.T) {
	t.Parallel()
	dir, r := newRepo(t)
	write(t, dir, "keep.php", "dirty")
	write(t, dir, "untracked.php", "u")
	write(t, dir, ".gitignore", "ignored.log\n")
	write(t, dir, "ignored.log", "x")

	rg, err := r.Resolve("origin/main")
	if err != nil {
		t.Fatal(err)
	}
	committed, _ := r.Changes(rg, false)
	if len(committed) != 4 {
		t.Fatalf("committed changes = %+v", committed)
	}
	all, err := r.Changes(rg, true)
	if err != nil {
		t.Fatal(err)
	}
	paths := map[string]Kind{}
	for _, c := range all {
		paths[c.Path] = c.Kind
	}
	if paths["keep.php"] != Modified || paths["untracked.php"] != Added || paths[".gitignore"] != Added {
		t.Errorf("uncommitted changes missing: %+v", all)
	}
	if _, ok := paths["ignored.log"]; ok {
		t.Error("git-ignored file must not be listed")
	}
	dirty, err := r.Dirty()
	if err != nil || !reflect.DeepEqual(dirty, []string{".gitignore", "keep.php", "untracked.php"}) {
		t.Errorf("Dirty() = %q, %v", dirty, err)
	}
}

func TestDefaultBaseFallbacks(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	run(t, dir, "init", "-q", "-b", "trunk")
	write(t, dir, "a", "a")
	run(t, dir, "add", "-A")
	run(t, dir, "commit", "-qm", "a")
	r, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.DefaultBase(); err != ErrNoBase {
		t.Fatalf("expected ErrNoBase, got %v", err)
	}
	run(t, dir, "branch", "master")
	if b, _ := r.DefaultBase(); b != "master" {
		t.Errorf("got %q, want master", b)
	}
	run(t, dir, "update-ref", "refs/remotes/origin/master", "HEAD")
	if b, _ := r.DefaultBase(); b != "origin/master" {
		t.Errorf("got %q, want origin/master", b)
	}
}

func TestMergeBaseOfDivergedBranch(t *testing.T) {
	t.Parallel()
	dir, r := newRepo(t)
	run(t, dir, "checkout", "-q", "-b", "other", "origin/main")
	write(t, dir, "other-only.php", "x")
	run(t, dir, "add", "-A")
	run(t, dir, "commit", "-qm", "other")
	run(t, dir, "checkout", "-q", "main")

	rg, err := r.Resolve("other")
	if err != nil {
		t.Fatal(err)
	}
	changes, _ := r.Changes(rg, false)
	for _, c := range changes {
		if c.Path == "other-only.php" {
			t.Fatal("changes from the other branch must not appear")
		}
	}
}

func TestResolveUnknownRef(t *testing.T) {
	t.Parallel()
	_, r := newRepo(t)
	if _, err := r.Resolve("nope"); err == nil || !strings.Contains(err.Error(), "unknown ref") {
		t.Fatalf("err = %v", err)
	}
}

func TestParseNameStatus(t *testing.T) {
	t.Parallel()
	got, err := parseNameStatus("C90\x00a\x00b\x00T\x00link\x00")
	if err != nil {
		t.Fatal(err)
	}
	want := []Change{{Kind: Added, Path: "b"}, {Kind: Modified, Path: "link"}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v", got)
	}
	if _, err := parseNameStatus("U\x00x\x00"); err == nil {
		t.Error("expected unmerged error")
	}
	if _, err := parseNameStatus("R100\x00only-one\x00"); err == nil {
		t.Error("expected truncation error")
	}
}
