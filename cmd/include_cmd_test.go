package cmd

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// includeProject adds a gitignored dist/ folder that the target deploys
// through an include pattern.
func includeProject(t *testing.T) string {
	t.Helper()
	dir := project(t, "staging")
	cfg, err := os.ReadFile(filepath.Join(dir, ".hoist/config.toml"))
	if err != nil {
		t.Fatal(err)
	}
	write(t, dir, ".hoist/config.toml", string(cfg)+"include = [\"/dist/\"]\n")
	write(t, dir, ".gitignore", "/dist/\n")
	git(t, dir, "add", ".gitignore")
	git(t, dir, "commit", "-qm", "ignore dist")
	write(t, dir, "dist/app.js", "new build")
	write(t, dir, "dist/same.js", "same")
	write(t, dir, "dist/eq.js", "abc")
	write(t, dir, "dist/new.js", "n")
	return dir
}

func includeServer() map[string]string {
	files := atBase()
	files["/www/dist/app.js"] = "old"
	files["/www/dist/same.js"] = "same"
	files["/www/dist/eq.js"] = "xyz"
	return files
}

func TestRangePushHintsAtChangedIncludeFiles(t *testing.T) {
	t.Parallel()
	dir := includeProject(t)
	mem := fakeServer(t, includeServer())
	out, errOut, code := run(t, dir, "push", "--yes")
	if code != 0 {
		t.Fatalf("code %d\n%s\n%s", code, out, errOut)
	}
	if !strings.Contains(out, "2 include files (/dist/) differ from the server by size") || !strings.Contains(out, "--with-includes") {
		t.Errorf("expected a size-only hint for app.js and new.js:\n%s", out)
	}
	if got := mustGet(t, mem, "/www/dist/app.js"); got != "old" {
		t.Errorf("without --with-includes dist/ must stay as it was, got %q", got)
	}
	if _, ok := mem.Get("/www/.hoist/deployed.json"); !ok {
		t.Error("include files do not make a range push partial")
	}
}

func TestWithIncludesUploadsChangedIncludeFiles(t *testing.T) {
	t.Parallel()
	dir := includeProject(t)
	mem := fakeServer(t, includeServer())
	if _, errOut, code := run(t, dir, "push", "--yes"); code != 0 {
		t.Fatal(errOut)
	}
	out, errOut, code := run(t, dir, "push", "--yes", "--with-includes", "--json")
	if code != 0 {
		t.Fatalf("code %d\n%s\n%s", code, out, errOut)
	}
	var doc struct {
		Result    string `json:"result"`
		MarkerSet bool   `json:"marker_written"`
		Uploads   []struct{ Path string }
		Includes  []struct{ Path, Kind string }
		Identical []string `json:"identical"`
		Files     []struct {
			Path, Status string
			Include      bool
		}
	}
	if err := json.Unmarshal([]byte(out), &doc); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	var inc []string
	for _, f := range doc.Includes {
		inc = append(inc, f.Kind+" "+f.Path)
	}
	sort.Strings(inc)
	if strings.Join(inc, ",") != "A dist/new.js,M dist/app.js,M dist/eq.js" || len(doc.Uploads) != 0 {
		t.Errorf("includes = %v, uploads = %v", inc, doc.Uploads)
	}
	if doc.Result != "complete" || len(doc.Files) != 3 || !doc.Files[0].Include || strings.Join(doc.Identical, ",") != "dist/same.js" {
		t.Errorf("unexpected run: %+v", doc)
	}
	for p, want := range map[string]string{"app.js": "new build", "eq.js": "abc", "new.js": "n", "same.js": "same"} {
		if got := mustGet(t, mem, "/www/dist/"+p); got != want {
			t.Errorf("%s = %q, want %q", p, got, want)
		}
	}

	// The include upload is backed up and can be rolled back like any push.
	if out, errOut, code := run(t, dir, "rollback", "--yes"); code != 0 {
		t.Fatalf("rollback: %d\n%s\n%s", code, out, errOut)
	}
	if got := mustGet(t, mem, "/www/dist/app.js"); got != "old" {
		t.Errorf("rollback: app.js = %q", got)
	}
	if _, ok := mem.Get("/www/dist/new.js"); ok {
		t.Error("rollback should remove the created include file")
	}
}

func TestWithIncludesFastSkipsEqualSizes(t *testing.T) {
	t.Parallel()
	dir := includeProject(t)
	cfg, _ := os.ReadFile(filepath.Join(dir, ".hoist/config.toml"))
	write(t, dir, ".hoist/config.toml", string(cfg)+"include_with_ranges = true\n")
	mem := fakeServer(t, includeServer())
	out, errOut, code := run(t, dir, "push", "--yes", "--fast")
	if code != 0 {
		t.Fatalf("code %d\n%s\n%s", code, out, errOut)
	}
	if !strings.Contains(out, "dist/app.js") || !strings.Contains(out, "dist/new.js") || strings.Contains(out, "--with-includes uploads") {
		t.Errorf("include_with_ranges should upload by size and print no hint:\n%s", out)
	}
	if got := mustGet(t, mem, "/www/dist/eq.js"); got != "xyz" {
		t.Errorf("--fast compares sizes only; eq.js = %q", got)
	}
	if got := mustGet(t, mem, "/www/dist/app.js"); got != "new build" {
		t.Errorf("app.js = %q", got)
	}
}
