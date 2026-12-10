package cmd

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"

	"github.com/rasalas/hoist/internal/meta"
	"github.com/rasalas/hoist/internal/remote"
	"github.com/rasalas/hoist/internal/remote/remotetest"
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
	write(t, dir, "dist/lib/deep.js", "deep")
	return dir
}

func includeServer() map[string]string {
	files := atBase()
	files["/www/dist/app.js"] = "old"
	files["/www/dist/same.js"] = "same"
	files["/www/dist/eq.js"] = "xyz"
	files["/www/dist/lib/deep.js"] = "deep"
	return files
}

// listCounter records the folders a run lists.
type listCounter struct {
	remote.Client
	mu    sync.Mutex
	dirs  []string
	reads []string
}

func (l *listCounter) List(ctx context.Context, dir string) ([]remote.Entry, error) {
	l.mu.Lock()
	l.dirs = append(l.dirs, dir)
	l.mu.Unlock()
	return l.Client.List(ctx, dir)
}

func (l *listCounter) Download(ctx context.Context, p string, w io.Writer, limit int64) error {
	l.mu.Lock()
	l.reads = append(l.reads, p)
	l.mu.Unlock()
	return l.Client.Download(ctx, p, w, limit)
}

func (l *listCounter) reset() (dirs, reads []string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	dirs, reads, l.dirs, l.reads = l.dirs, l.reads, nil, nil
	return dirs, reads
}

type includeDoc struct {
	Result    string `json:"result"`
	ExitCode  int    `json:"exit_code"`
	MarkerSet bool   `json:"marker_written"`
	Uploads   []struct{ Path string }
	Deletes   []struct {
		Path    string
		Include bool
	}
	Includes     []struct{ Path, Kind string }
	Identical    []string `json:"identical"`
	IncludesW    bool     `json:"includes_written"`
	IncludeCheck *struct {
		Mode      string   `json:"mode"`
		Unchanged int      `json:"unchanged"`
		Listed    int      `json:"folders_listed"`
		Tampered  []string `json:"tampered"`
	} `json:"include_check"`
	Files []struct {
		Path, Op, Status string
		Include          bool
	}
}

func pushJSON(t *testing.T, dir string, wantCode int, args ...string) includeDoc {
	t.Helper()
	out, errOut, code := run(t, dir, append([]string{"push", "--json"}, args...)...)
	if code != wantCode {
		t.Fatalf("push %v: code %d, want %d\n%s\n%s", args, code, wantCode, out, errOut)
	}
	var doc includeDoc
	if err := json.Unmarshal([]byte(out), &doc); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	return doc
}

func includePaths(doc includeDoc) string {
	var inc []string
	for _, f := range doc.Includes {
		inc = append(inc, f.Kind+" "+f.Path)
	}
	sort.Strings(inc)
	return strings.Join(inc, ",")
}

func readIncludes(t *testing.T, mem *remotetest.Mem) *meta.Includes {
	t.Helper()
	m, err := meta.ParseIncludes([]byte(mustGet(t, mem, "/www/.hoist/includes.json")))
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func TestFirstPushComparesIncludeFilesAndRecordsThem(t *testing.T) {
	t.Parallel()
	dir := includeProject(t)
	mem := fakeServer(t, includeServer())
	doc := pushJSON(t, dir, 0, "--yes")
	if got := includePaths(doc); got != "A dist/new.js,M dist/app.js,M dist/eq.js" || len(doc.Uploads) != 2 {
		t.Errorf("includes = %v, uploads = %v", got, doc.Uploads)
	}
	if doc.Result != "complete" || !doc.MarkerSet || !doc.IncludesW || doc.IncludeCheck == nil || doc.IncludeCheck.Mode != "compare" {
		t.Errorf("unexpected run: %+v", doc)
	}
	for p, want := range map[string]string{"app.js": "new build", "eq.js": "abc", "new.js": "n", "same.js": "same"} {
		if got := mustGet(t, mem, "/www/dist/"+p); got != want {
			t.Errorf("%s = %q, want %q", p, got, want)
		}
	}
	m := readIncludes(t, mem)
	var keys []string
	for k := range m.Files {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	if strings.Join(keys, ",") != "dist/app.js,dist/eq.js,dist/lib/deep.js,dist/new.js,dist/same.js" {
		t.Errorf("manifest records %v", keys)
	}
	if m.Files["dist/app.js"].ModTime.IsZero() {
		t.Error("the manifest should record the server's time of uploaded files")
	}
	if fi, err := os.Stat(filepath.Join(dir, ".hoist", "cache")); err == nil {
		t.Errorf("the first push hashes nothing locally, yet the cache exists (%v)", fi.Mode())
	}

	// The include upload is backed up and can be rolled back like any push;
	// the rollback updates the manifest to what it put back.
	if out, errOut, code := run(t, dir, "rollback", "--yes"); code != 0 {
		t.Fatalf("rollback: %d\n%s\n%s", code, out, errOut)
	}
	if got := mustGet(t, mem, "/www/dist/app.js"); got != "old" {
		t.Errorf("rollback: app.js = %q", got)
	}
	if _, ok := mem.Get("/www/dist/new.js"); ok {
		t.Error("rollback should remove the created include file")
	}
	m = readIncludes(t, mem)
	if _, ok := m.Files["dist/new.js"]; ok || m.Files["dist/app.js"].Size != 3 {
		t.Errorf("manifest after rollback: %+v", m.Files)
	}
}

func TestSecondPushSkipsUnchangedIncludeFoldersWithoutListing(t *testing.T) {
	t.Parallel()
	dir := includeProject(t)
	mem := remotetest.NewMem(includeServer())
	lc := &listCounter{Client: mem}
	fakeServerClient(t, lc)
	pushJSON(t, dir, 0, "--yes")
	lc.reset()

	doc := pushJSON(t, dir, 0, "--yes")
	dirs, reads := lc.reset()
	if doc.Result != "nothing" || doc.IncludeCheck == nil || doc.IncludeCheck.Mode != "manifest" || doc.IncludeCheck.Unchanged != 5 || doc.IncludeCheck.Listed != 0 {
		t.Errorf("second push: %+v", doc)
	}
	for _, d := range dirs {
		if strings.Contains(d, "dist") {
			t.Errorf("listed %s although nothing changed (%v)", d, dirs)
		}
	}
	for _, r := range reads {
		if strings.Contains(r, "dist/") {
			t.Errorf("downloaded %s although nothing changed", r)
		}
	}

	// One changed file: only its folder is listed, the unchanged sub-folder is not.
	write(t, dir, "dist/app.js", "newer build")
	doc = pushJSON(t, dir, 0, "--yes")
	dirs, _ = lc.reset()
	if got := includePaths(doc); got != "M dist/app.js" {
		t.Errorf("changed include: %v", got)
	}
	for _, d := range dirs {
		if strings.HasSuffix(d, "dist/lib") {
			t.Errorf("listed the unchanged folder %s", d)
		}
	}
	if got := mustGet(t, mem, "/www/dist/app.js"); got != "newer build" {
		t.Errorf("app.js = %q", got)
	}

	// A removed file hoist uploaded becomes a delete candidate.
	if err := os.Remove(filepath.Join(dir, "dist/new.js")); err != nil {
		t.Fatal(err)
	}
	doc = pushJSON(t, dir, 0, "--yes")
	if len(doc.Deletes) != 1 || doc.Deletes[0].Path != "dist/new.js" || !doc.Deletes[0].Include || doc.Result != "nothing" {
		t.Errorf("unarmed include delete: %+v", doc)
	}
	if _, ok := mem.Get("/www/dist/new.js"); !ok {
		t.Error("deletes run only when armed")
	}
	doc = pushJSON(t, dir, 0, "--yes", "--delete")
	if _, ok := mem.Get("/www/dist/new.js"); ok || doc.Result != "complete" {
		t.Errorf("armed include delete: %+v", doc)
	}
	if _, ok := readIncludes(t, mem).Files["dist/new.js"]; ok {
		t.Error("the manifest still records the deleted file")
	}

	// A server file hoist never uploaded is never a delete candidate.
	if err := mem.Upload(context.Background(), strings.NewReader("theirs"), "/www/dist/foreign.js"); err != nil {
		t.Fatal(err)
	}
	doc = pushJSON(t, dir, 0, "--yes", "--delete")
	if len(doc.Deletes) != 0 {
		t.Errorf("proposed deleting a file hoist did not upload: %+v", doc.Deletes)
	}
}

func TestIncludeFileChangedOnTheServerIsDrift(t *testing.T) {
	t.Parallel()
	dir := includeProject(t)
	mem := fakeServer(t, includeServer())
	pushJSON(t, dir, 0, "--yes")
	if err := mem.Upload(context.Background(), strings.NewReader("patched on the server"), "/www/dist/same.js"); err != nil {
		t.Fatal(err)
	}
	write(t, dir, "dist/app.js", "another build") // makes the folder differ, so it is listed
	doc := pushJSON(t, dir, 3, "--yes")
	if doc.IncludeCheck == nil || strings.Join(doc.IncludeCheck.Tampered, ",") != "dist/same.js" {
		t.Errorf("tamper check: %+v", doc.IncludeCheck)
	}
	if got := mustGet(t, mem, "/www/dist/same.js"); got != "patched on the server" {
		t.Errorf("drift must stop the push, same.js = %q", got)
	}
	doc = pushJSON(t, dir, 0, "--yes", "--force")
	if got := mustGet(t, mem, "/www/dist/same.js"); got != "same" || doc.Result != "complete" {
		t.Errorf("--force: same.js = %q, %+v", got, doc)
	}
}

func TestPushRecordsIncludeFilesTheServerAlreadyHas(t *testing.T) {
	t.Parallel()
	dir := includeProject(t)
	files := includeServer()
	files["/www/index.php"] = "v2"
	files["/www/.gitignore"] = "/dist/\n"
	delete(files, "/www/old.php")
	files["/www/dist/app.js"] = "new build"
	files["/www/dist/eq.js"] = "abc"
	files["/www/dist/new.js"] = "n"
	mem := fakeServer(t, files)
	doc := pushJSON(t, dir, 0, "--yes")
	if doc.Result != "nothing" || !doc.IncludesW {
		t.Errorf("expected only the manifest to be recorded: %+v", doc)
	}
	if len(readIncludes(t, mem).Files) != 5 {
		t.Errorf("manifest %v", readIncludes(t, mem).Files)
	}
	if bs, _ := filepath.Glob(filepath.Join(dir, ".hoist", "backups", "2*")); len(bs) > 0 {
		t.Errorf("recording the manifest left backups %v", bs)
	}
}

// With no git changes since the marker, include files the server already
// has are still recorded.
func TestEmptyRangeStillRecordsIncludeFiles(t *testing.T) {
	t.Parallel()
	dir := includeProject(t)
	files := includeServer()
	files["/www/dist/app.js"] = "new build"
	files["/www/dist/eq.js"] = "abc"
	files["/www/dist/new.js"] = "n"
	mem := fakeServer(t, files)
	pushJSON(t, dir, 0, "--yes", "--no-includes", "--delete")
	if _, ok := mem.Get("/www/.hoist/includes.json"); ok {
		t.Fatal("--no-includes wrote the manifest")
	}
	doc := pushJSON(t, dir, 0, "--yes")
	if doc.Result != "nothing" || !doc.IncludesW || len(readIncludes(t, mem).Files) != 5 {
		t.Errorf("expected the manifest to be recorded: %+v", doc)
	}
	if bs, _ := filepath.Glob(filepath.Join(dir, ".hoist", "backups", "2*")); len(bs) != 1 {
		t.Errorf("backups %v", bs)
	}
}

func TestNoIncludesLeavesIncludeFilesOut(t *testing.T) {
	t.Parallel()
	dir := includeProject(t)
	mem := fakeServer(t, includeServer())
	doc := pushJSON(t, dir, 0, "--yes", "--no-includes")
	if len(doc.Includes) != 0 || doc.IncludeCheck == nil || doc.IncludeCheck.Mode != "off" {
		t.Errorf("--no-includes: %+v", doc)
	}
	if got := mustGet(t, mem, "/www/dist/app.js"); got != "old" {
		t.Errorf("--no-includes must leave dist/ alone, got %q", got)
	}
	if _, ok := mem.Get("/www/.hoist/deployed.json"); !ok {
		t.Error("include files do not make a range push partial")
	}
	// --with-includes is still accepted.
	pushJSON(t, dir, 0, "--yes", "--with-includes")
	if got := mustGet(t, mem, "/www/dist/app.js"); got != "new build" {
		t.Errorf("app.js = %q", got)
	}
}

func TestFastComparesIncludeSizesWithoutManifest(t *testing.T) {
	t.Parallel()
	dir := includeProject(t)
	cfg, _ := os.ReadFile(filepath.Join(dir, ".hoist/config.toml"))
	write(t, dir, ".hoist/config.toml", string(cfg)+"include_with_ranges = true\n")
	mem := fakeServer(t, includeServer())
	out, errOut, code := run(t, dir, "push", "--yes", "--fast")
	if code != 0 {
		t.Fatalf("code %d\n%s\n%s", code, out, errOut)
	}
	if !strings.Contains(out, "dist/app.js") || !strings.Contains(out, "dist/new.js") || !strings.Contains(out, "no include manifest on the server yet") {
		t.Errorf("expected a size comparison:\n%s", out)
	}
	if got := mustGet(t, mem, "/www/dist/eq.js"); got != "xyz" {
		t.Errorf("--fast compares sizes only; eq.js = %q", got)
	}
	if _, ok := readIncludes(t, mem).Files["dist/eq.js"]; ok {
		t.Error("a file compared by size only must not be recorded")
	}
}

func TestApplyRefusesWhenTheIncludeManifestChanged(t *testing.T) {
	t.Parallel()
	dir := includeProject(t)
	cfg, _ := os.ReadFile(filepath.Join(dir, ".hoist/config.toml"))
	write(t, dir, ".hoist/config.toml", strings.Replace(string(cfg), "env = \"staging\"\n", "", 1))
	mem := fakeServer(t, includeServer())
	id := savePlan(t, dir)
	if _, ok := mem.Get("/www/.hoist/includes.json"); ok {
		t.Fatal("--plan must not write the manifest")
	}
	doc := pushJSON(t, dir, 0, "--apply", id)
	if got := includePaths(doc); got != "A dist/new.js,M dist/app.js,M dist/eq.js" || !doc.IncludesW {
		t.Errorf("apply: %v %+v", got, doc)
	}

	write(t, dir, "dist/app.js", "v3")
	id = savePlan(t, dir)
	if err := mem.Upload(context.Background(), strings.NewReader(`{"schema":1,"files":{}}`), "/www/.hoist/includes.json"); err != nil {
		t.Fatal(err)
	}
	pushJSON(t, dir, 3, "--apply", id)
	if got := mustGet(t, mem, "/www/dist/app.js"); got != "new build" {
		t.Errorf("a refused apply changed app.js to %q", got)
	}
}

func TestPushAllRecordsIncludeFiles(t *testing.T) {
	t.Parallel()
	dir := includeProject(t)
	mem := remotetest.NewMem(includeServer())
	lc := &listCounter{Client: mem}
	fakeServerClient(t, lc)
	doc := pushJSON(t, dir, 0, "--yes", "--all")
	if doc.Result != "complete" || !doc.MarkerSet || !doc.IncludesW || doc.IncludeCheck == nil || doc.IncludeCheck.Mode != "compare" {
		t.Fatalf("first --all: %+v", doc)
	}
	if got := includePaths(doc); got != "A dist/new.js,M dist/app.js,M dist/eq.js" {
		t.Errorf("includes = %v", got)
	}
	for _, f := range doc.Files {
		if strings.HasPrefix(f.Path, "dist/") != f.Include {
			t.Errorf("%s: include = %v", f.Path, f.Include)
		}
	}
	if m := readIncludes(t, mem); len(m.Files) != 5 {
		t.Errorf("manifest %v", m.Files)
	}

	// With the manifest, --all compares include files like a range push.
	lc.reset()
	doc = pushJSON(t, dir, 0, "--yes", "--all")
	_, reads := lc.reset()
	if doc.Result != "nothing" || doc.IncludeCheck == nil || doc.IncludeCheck.Mode != "manifest" || doc.IncludeCheck.Unchanged != 5 {
		t.Errorf("second --all: %+v", doc)
	}
	for _, r := range reads {
		if strings.Contains(r, "dist/") {
			t.Errorf("downloaded %s although the manifest records it", r)
		}
	}

	if err := os.Remove(filepath.Join(dir, "dist/new.js")); err != nil {
		t.Fatal(err)
	}
	doc = pushJSON(t, dir, 0, "--yes", "--all", "--delete")
	if len(doc.Deletes) != 1 || !doc.Deletes[0].Include || doc.Result != "complete" || !doc.MarkerSet {
		t.Errorf("--all --delete: %+v", doc)
	}
	if _, ok := readIncludes(t, mem).Files["dist/new.js"]; ok {
		t.Error("the manifest still records the deleted file")
	}
}

func TestPushAllNoIncludesUploadsAndRecordsIncludeFiles(t *testing.T) {
	t.Parallel()
	dir := includeProject(t)
	mem := fakeServer(t, includeServer())
	doc := pushJSON(t, dir, 0, "--yes", "--all", "--no-includes")
	if doc.Result != "complete" || !doc.MarkerSet || doc.IncludeCheck == nil || doc.IncludeCheck.Mode != "off" {
		t.Fatalf("--all --no-includes: %+v", doc)
	}
	if got := mustGet(t, mem, "/www/dist/app.js"); got != "new build" {
		t.Errorf("--all still uploads include files, app.js = %q", got)
	}
	if m := readIncludes(t, mem); len(m.Files) != 5 {
		t.Errorf("manifest %v", m.Files)
	}
}

func TestIncludeDeletesRemoveFoldersTheyLeaveEmpty(t *testing.T) {
	t.Parallel()
	dir := includeProject(t)
	write(t, dir, "dist/pkg/a/one.js", "1")
	write(t, dir, "dist/pkg/two.js", "2")
	write(t, dir, "dist/lib/other.js", "o")
	mem := fakeServer(t, includeServer())
	pushJSON(t, dir, 0, "--yes")
	if err := mem.Upload(context.Background(), strings.NewReader("theirs"), "/www/dist/lib/foreign.js"); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"dist/pkg", "dist/lib/deep.js", "dist/lib/other.js"} {
		if err := os.RemoveAll(filepath.Join(dir, p)); err != nil {
			t.Fatal(err)
		}
	}
	out, errOut, code := run(t, dir, "push", "--delete", "--plan")
	if code != 0 || !strings.Contains(out+errOut, "the deletes leave 2 folders empty, removed with them: dist/pkg/a/, dist/pkg/") {
		t.Fatalf("the plan should name the folders: %d\n%s\n%s", code, out, errOut)
	}
	var doc struct {
		includeDoc
		RemovedDirs []string `json:"removed_dirs"`
	}
	out, errOut, code = run(t, dir, "push", "--json", "--yes", "--delete")
	if err := json.Unmarshal([]byte(out), &doc); err != nil || code != 0 {
		t.Fatalf("%d %v\n%s\n%s", code, err, out, errOut)
	}
	if strings.Join(doc.RemovedDirs, ",") != "dist/pkg/a,dist/pkg" || len(doc.Deletes) != 4 {
		t.Errorf("removed_dirs = %v, deletes = %+v", doc.RemovedDirs, doc.Deletes)
	}
	if mem.Dirs["/www/dist/pkg"] || mem.Dirs["/www/dist/pkg/a"] {
		t.Error("the emptied package folders should be gone")
	}
	if !mem.Dirs["/www/dist/lib"] || mustGet(t, mem, "/www/dist/lib/foreign.js") != "theirs" {
		t.Error("a folder with a file hoist did not upload must stay")
	}

	out, errOut, code = run(t, dir, "rollback", "--yes")
	if code != 0 || !strings.Contains(out, "recreates the folder dist/pkg/a/") {
		t.Fatalf("rollback: %d\n%s\n%s", code, out, errOut)
	}
	if mustGet(t, mem, "/www/dist/pkg/a/one.js") != "1" || mustGet(t, mem, "/www/dist/pkg/two.js") != "2" {
		t.Errorf("rollback should restore the package: %v", mem.Paths())
	}
	m, err := meta.ParseIncludes([]byte(mustGet(t, mem, "/www/.hoist/includes.json")))
	if err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"dist/pkg/a/one.js", "dist/pkg/two.js"} {
		if _, ok := m.Files[k]; !ok {
			t.Errorf("rollback should record %s in the manifest again: %v", k, m.Files)
		}
	}
}
