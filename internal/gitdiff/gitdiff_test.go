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

func TestResolveExactSkipsMergeBase(t *testing.T) {
	dir, r := newRepo(t)
	first := run(t, dir, "rev-parse", "HEAD~1")
	rg, err := r.ResolveExact(first, "deployed")
	if err != nil {
		t.Fatal(err)
	}
	if !rg.Exact || rg.Base != first || rg.Commits != 1 || rg.BaseRef != "deployed" {
		t.Errorf("range = %+v", rg)
	}
	// A commit on another branch is diffed directly, not via its merge-base.
	run(t, dir, "checkout", "-q", "-b", "side", first)
	write(t, dir, "side.php", "s")
	run(t, dir, "add", "-A")
	run(t, dir, "commit", "-qm", "side")
	side := run(t, dir, "rev-parse", "HEAD")
	run(t, dir, "checkout", "-q", "main")
	rg, err = r.ResolveExact(side, "")
	if err != nil {
		t.Fatal(err)
	}
	ch, err := r.Changes(rg, false)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, c := range ch {
		if c.Path == "side.php" && c.Kind == Deleted {
			found = true
		}
	}
	if !found {
		t.Errorf("side.php should be deleted when going from side to main: %+v", ch)
	}
	if _, err := r.ResolveExact("0123456789abcdef0123456789abcdef01234567", ""); err == nil {
		t.Error("expected unknown commit error")
	}
}

func TestCommitBefore(t *testing.T) {
	dir := t.TempDir()
	run(t, dir, "init", "-q", "-b", "main")
	var shas []string
	for i, date := range []string{"2026-01-10T12:00:00Z", "2026-02-10T12:00:00Z", "2026-03-10T12:00:00Z"} {
		write(t, dir, "f.txt", strings.Repeat("x", i+1))
		run(t, dir, "add", "-A")
		cmd := exec.Command("git", "commit", "-qm", "c")
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.invalid", "GIT_COMMITTER_NAME=t",
			"GIT_COMMITTER_EMAIL=t@example.invalid", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_AUTHOR_DATE="+date, "GIT_COMMITTER_DATE="+date)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%v %s", err, out)
		}
		shas = append(shas, run(t, dir, "rev-parse", "HEAD"))
	}
	r, _ := Open(dir)
	cases := map[string]string{"2026-02-15": shas[1], "2026-03-11": shas[2], "2026-02-10T11:00:00Z": shas[0]}
	for date, want := range cases {
		got, err := r.CommitBefore(date)
		if err != nil || got != want {
			t.Errorf("CommitBefore(%q) = %s, %v; want %s", date, Short(got), err, Short(want))
		}
	}
	if _, err := r.CommitBefore("2025-12-31"); err == nil || !strings.Contains(err.Error(), "no commit") {
		t.Errorf("before the first commit: %v", err)
	}
}

func TestBlobsAndTree(t *testing.T) {
	dir, r := newRepo(t)
	b, err := r.OpenBlobs()
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	for _, c := range []struct {
		rev, path, want string
		ok              bool
	}{
		{"HEAD", "edit.php", "v2", true},
		{"HEAD~1", "edit.php", "v1", true},
		{"HEAD", "gone.php", "", false},
		{"HEAD", "new dir/ä.php", "new", true},
		{"HEAD", "new", "", false}, // a tree, not a file
		{"HEAD", "keep.php", "keep", true},
		{"HEAD", "new dir/not there.php", "", false}, // the reply repeats the path with its space
		{"HEAD", "edit.php", "v2", true},
	} {
		data, ok, err := b.Get(c.rev, c.path)
		if err != nil || ok != c.ok || string(data) != c.want {
			t.Errorf("Get(%s, %s) = %q, %v, %v", c.rev, c.path, data, ok, err)
		}
	}
	files, err := r.Tree("HEAD")
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]int64{}
	for _, f := range files {
		got[f.Path] = f.Size
	}
	if len(got) != 4 || got["edit.php"] != 2 || got["new dir/ä.php"] != 3 {
		t.Errorf("tree = %v", got)
	}
	if HasCommit := r.HasCommit("HEAD"); !HasCommit || r.HasCommit("deadbeef") {
		t.Error("HasCommit")
	}
	_ = dir
}

func TestUnifiedDiff(t *testing.T) {
	d, err := UnifiedDiff("index.php (base)", []byte("a\nb\nc\n"), "index.php (server)", []byte("a\nB\nc\n"))
	if err != nil {
		t.Fatal(err)
	}
	want := "--- index.php (base)\n+++ index.php (server)\n@@ -1,3 +1,3 @@\n a\n-b\n+B\n c"
	if d != want {
		t.Errorf("diff =\n%s", d)
	}
	d, _ = UnifiedDiff("x", []byte{0, 1, 2}, "y", []byte{0, 1, 3})
	if d != "Binary files x and y differ" {
		t.Errorf("binary diff = %q", d)
	}
	if d, _ := UnifiedDiff("x", []byte("same"), "y", []byte("same")); d != "" {
		t.Errorf("equal = %q", d)
	}
}

// A file with other line endings shows its real edits, not every line.
func TestDiffAcrossLineEndings(t *testing.T) {
	server, local := []byte("a\r\nb\r\nc\r\n"), []byte("a\nB\nc\n")
	if add, del, ok := Count(server, local); add != 1 || del != 1 || !ok {
		t.Errorf("Count = +%d -%d %v", add, del, ok)
	}
	d, err := UnifiedDiff("x (server)", server, "x (new)", local)
	if want := "line endings: CRLF before, LF after\n--- x (server)\n+++ x (new)\n@@ -1,3 +1,3 @@\n a\n-b\n+B\n c"; err != nil || d != want {
		t.Errorf("diff = %q, %v", d, err)
	}
	if d, _ = UnifiedDiff("x", server, "y", []byte("a\nb\nc\n")); d != "line endings: CRLF before, LF after" {
		t.Errorf("only line endings: %q", d)
	}
	if add, del, _ := Count(server, []byte("a\nb\nc\n")); add+del != 0 {
		t.Errorf("only line endings count as +%d -%d", add, del)
	}
	// The same style on both sides needs no note; a lone CR is content.
	if d, _ = UnifiedDiff("x", []byte("a\r\n"), "y", []byte("b\r\n")); strings.Contains(d, "line endings") {
		t.Errorf("same style: %q", d)
	}
	if add, del, _ := Count([]byte("a\n"), []byte("a\r\r\n")); add != 1 || del != 1 {
		t.Errorf("a lone CR counts as +%d -%d", add, del)
	}
}
