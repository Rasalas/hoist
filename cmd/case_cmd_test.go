package cmd

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// caseProject renames Foo.php to foo.php in the commit after the base.
func caseProject(t *testing.T) string {
	t.Helper()
	dir := project(t, "staging")
	git(t, dir, "checkout", "-q", "origin/main")
	write(t, dir, "Foo.php", "f")
	git(t, dir, "add", "Foo.php")
	git(t, dir, "commit", "-qm", "foo")
	git(t, dir, "update-ref", "refs/remotes/origin/main", "HEAD")
	git(t, dir, "mv", "Foo.php", "foo.php")
	git(t, dir, "commit", "-qm", "lower case")
	return dir
}

func TestCaseOnlyRenameRemovesTheOldNameWithoutDelete(t *testing.T) {
	t.Parallel()
	dir := caseProject(t)
	mem := fakeServer(t, map[string]string{"/www/index.php": "v1", "/www/old.php": "x", "/www/Foo.php": "f"})
	out, errOut, code := run(t, dir, "push", "--yes", "--json")
	if code != 0 {
		t.Fatalf("code %d\n%s\n%s", code, out, errOut)
	}
	if _, ok := mem.Get("/www/Foo.php"); ok {
		t.Error("Foo.php is still on the server")
	}
	if got := mustGet(t, mem, "/www/foo.php"); got != "f" {
		t.Errorf("foo.php = %q", got)
	}
	if _, ok := mem.Get("/www/old.php"); !ok {
		t.Error("old.php was deleted without --delete")
	}
	var doc struct {
		Deletes []struct {
			Path   string `json:"path"`
			CaseOf string `json:"case_of"`
		} `json:"deletes"`
	}
	if err := json.Unmarshal([]byte(out), &doc); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, d := range doc.Deletes {
		found = found || d.Path == "Foo.php" && d.CaseOf == "foo.php"
	}
	if !found {
		t.Errorf("deletes %+v", doc.Deletes)
	}
}

func TestCaseOnlyRenameShowsInThePlan(t *testing.T) {
	t.Parallel()
	dir := caseProject(t)
	out, errOut, code := run(t, dir, "status")
	if code != 0 || !strings.Contains(out, "(old case of foo.php)") {
		t.Fatalf("code %d\n%s\n%s", code, out, errOut)
	}
}

func TestExplicitPathRemovesAStaleCaseTwin(t *testing.T) {
	t.Parallel()
	dir := project(t, "staging")
	write(t, dir, "foo.php", "new")
	git(t, dir, "add", "foo.php")
	git(t, dir, "commit", "-qm", "foo")
	mem := fakeServer(t, map[string]string{"/www/index.php": "v2", "/www/Foo.php": "old"})
	out, errOut, code := run(t, dir, "push", "--yes", "foo.php")
	if code != 0 {
		t.Fatalf("code %d\n%s\n%s", code, out, errOut)
	}
	if _, ok := mem.Get("/www/Foo.php"); ok {
		t.Errorf("Foo.php is still on the server\n%s", out)
	}
	if !strings.Contains(out, "Foo.php") {
		t.Errorf("the plan does not show Foo.php:\n%s", out)
	}
}

func TestCaseClashIsAWarning(t *testing.T) {
	t.Parallel()
	dir := project(t, "staging")
	write(t, dir, "foo.php", "new")
	git(t, dir, "add", "foo.php")
	git(t, dir, "commit", "-qm", "foo")
	write(t, dir, ".hoist/config.toml", strings.Replace(readFile(t, dir, ".hoist/config.toml"), "[targets.web]\n", "[targets.web]\nignore = [\"Foo.php\"]\n", 1))
	fakeServer(t, map[string]string{"/www/index.php": "v2", "/www/Foo.php": "old"})
	out, errOut, code := run(t, dir, "push", "--yes", "foo.php")
	if code != 0 || !strings.Contains(out+errOut, "differ only in case") {
		t.Fatalf("code %d\n%s\n%s", code, out, errOut)
	}
}

func readFile(t *testing.T, dir, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, name))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}
