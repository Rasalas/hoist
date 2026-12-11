package cmd

import (
	"strings"
	"testing"
)

const ignoreDocs = "\nignore = [\"/docs/\", \"/README.md\"]\n"

// What README says about the target's ignore patterns: a path ignored after
// it was deployed is left out of every command, and its copy stays on the server.
func TestIgnoringAPathLeavesItsServerCopy(t *testing.T) {
	t.Parallel()
	dir := project(t, "staging")
	git(t, dir, "config", "core.autocrlf", "false")
	write(t, dir, "docs/setup.md", "setup\n")
	write(t, dir, "docs/old.md", "old\n")
	write(t, dir, "README.md", "readme\n")
	git(t, dir, "add", "docs", "README.md")
	git(t, dir, "commit", "-qm", "docs")
	mem := fakeServer(t, atBase())
	if out, errOut, code := run(t, dir, "push", "--yes", "--delete"); code != 0 {
		t.Fatalf("first push: %d\n%s\n%s", code, out, errOut)
	}
	onServer := func(want bool) {
		t.Helper()
		for _, f := range []string{"docs/setup.md", "docs/old.md", "README.md"} {
			if _, ok := mem.Get("/www/" + f); ok != want {
				t.Errorf("%s on the server: %v", f, ok)
			}
		}
	}

	config := readLocal(t, dir, ".hoist/config.toml")
	write(t, dir, ".hoist/config.toml", config+ignoreDocs)
	write(t, dir, "docs/setup.md", "setup 2\n")
	git(t, dir, "rm", "-q", "docs/old.md")
	git(t, dir, "commit", "-qam", "more docs")
	for _, args := range [][]string{{"push", "--yes", "--delete"}, {"push", "--yes", "docs/setup.md"}} {
		if out, _, code := run(t, dir, args...); code != 0 || !strings.Contains(out, "skipped docs/setup.md (ignored)") {
			t.Errorf("%v: %d\n%s", args, code, out)
		}
	}
	if out, _, code := run(t, dir, "push", "--yes", "--all", "--delete"); code != 0 || strings.Contains(out, "docs/") {
		t.Errorf("--all: %d\n%s", code, out)
	}
	if out, _, code := run(t, dir, "verify", "--extra"); code != 0 || !strings.Contains(out, "no extra files on the server") || strings.Contains(out, "docs/") {
		t.Errorf("verify --extra: %d\n%s", code, out)
	}
	onServer(true)

	// The way to remove the copies: take the pattern out, delete the files
	// locally, push the deletes, put both back.
	write(t, dir, ".hoist/config.toml", config)
	git(t, dir, "rm", "-rq", "docs", "README.md")
	if out, errOut, code := run(t, dir, "push", "-u", "--yes", "--delete"); code != 0 {
		t.Fatalf("removing: %d\n%s\n%s", code, out, errOut)
	}
	onServer(false)
	git(t, dir, "reset", "-q", "--hard")
	write(t, dir, ".hoist/config.toml", config+ignoreDocs)
	if out, _, code := run(t, dir, "push", "--yes", "--delete"); code != 0 || !strings.Contains(out, "Nothing to hoist") {
		t.Errorf("afterwards: %d\n%s", code, out)
	}
	onServer(false)
}

// A release is built without ignored paths, so the next push takes them off the live site.
func TestIgnoredPathsAreNotInTheNextRelease(t *testing.T) {
	t.Parallel()
	dir := sshProject(t, "")
	commitChange(t, dir, "docs/setup.md", "setup\n")
	mem, _ := releaseServer(t, nil)
	if out, errOut, code := run(t, dir, "push", "--yes"); code != 0 {
		t.Fatalf("first push: %d\n%s\n%s", code, out, errOut)
	}
	if _, ok := mem.Get("/www/releases/" + currentRelease(t, mem) + "/docs/setup.md"); !ok {
		t.Fatal("docs/setup.md missing in the first release")
	}
	config := readLocal(t, dir, ".hoist/config.toml")
	write(t, dir, ".hoist/config.toml", strings.Replace(config, "remote_root", "ignore = [\"/docs/\"]\nremote_root", 1))
	commitChange(t, dir, "index.php", "v3")
	if out, errOut, code := run(t, dir, "push", "--yes"); code != 0 {
		t.Fatalf("second push: %d\n%s\n%s", code, out, errOut)
	}
	if _, ok := mem.Get("/www/releases/" + currentRelease(t, mem) + "/docs/setup.md"); ok {
		t.Error("docs/setup.md is in the release built without it")
	}
}
