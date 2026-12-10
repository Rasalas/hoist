package cmd

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rasalas/hoist/internal/deploy"
	"github.com/rasalas/hoist/internal/remote/remotetest"
	"github.com/rasalas/hoist/internal/snapshot"
)

const testMarker = `{"schema":1,"commit":"0123456789abcdef0123456789abcdef01234567","target":"web"}`

func siteServer() map[string]string {
	return map[string]string{
		"/www/index.php":                     "v1",
		"/www/.htaccess":                     "Deny from all",
		"/www/wp-content/uploads/a.jpg":      "JPEG",
		"/www/wp-content/cache/page.html":    "cached",
		"/www/sub dir/grüße.txt":             "hallo",
		"/www/.hoist/deployed.json":          testMarker,
		"/www/.index.php.hoist-1a2b3c4d.tmp": "leftover",
	}
}

func snapshots(t *testing.T, dir string) []*snapshot.Manifest {
	t.Helper()
	all, err := snapshot.Store{Dir: filepath.Join(dir, ".hoist", "snapshots")}.List("")
	if err != nil {
		t.Fatal(err)
	}
	return all
}

func TestBackupCopiesTheServerIncrementally(t *testing.T) {
	t.Parallel()
	dir := project(t, "")
	mem := fakeServer(t, siteServer())
	out, errOut, code := run(t, dir, "backup", "--exclude", "/wp-content/cache/")
	if code != 0 {
		t.Fatalf("code %d\n%s\n%s", code, out, errOut)
	}
	all := snapshots(t, dir)
	if len(all) != 1 || !all[0].Complete || len(all[0].Files) != 4 || !sameJSON(all[0].Marker, []byte(testMarker)) || all[0].HoistVersion == "" {
		t.Fatalf("snapshot %+v", all)
	}
	first := all[0]
	for _, f := range first.Files {
		if strings.Contains(f.Path, ".hoist") || strings.Contains(f.Path, "cache") {
			t.Errorf("should be left out: %s", f.Path)
		}
	}

	_ = mem.Upload(context.Background(), strings.NewReader("v2"), "/www/index.php")
	out, errOut, code = run(t, dir, "backup", "--jobs", "3")
	if code != 0 {
		t.Fatalf("code %d\n%s\n%s", code, out, errOut)
	}
	all = snapshots(t, dir)
	second := all[1]
	if second.Base != first.ID || len(second.Files) != 5 {
		t.Fatalf("second %+v", second)
	}
	sdir := func(m *snapshot.Manifest) string { return filepath.Join(dir, ".hoist", "snapshots", m.ID) }
	a, _ := os.Stat(snapshot.FilePath(sdir(first), ".htaccess"))
	b, _ := os.Stat(snapshot.FilePath(sdir(second), ".htaccess"))
	if !os.SameFile(a, b) {
		t.Error("unchanged .htaccess should be hard-linked")
	}
	if got, _ := os.ReadFile(snapshot.FilePath(sdir(second), "index.php")); string(got) != "v2" {
		t.Errorf("index.php = %q", got)
	}

	out, _, code = run(t, dir, "backup", "--full", "--archive")
	if code != 0 {
		t.Fatal(out)
	}
	all = snapshots(t, dir)
	if len(all) != 3 || !all[2].Archive {
		t.Fatalf("archive not listed: %+v", all[2])
	}
	for _, f := range all[2].Files {
		if f.Linked {
			t.Errorf("--full must not link %s", f.Path)
		}
	}

	out, _, _ = run(t, dir, "backup", "--list")
	if strings.Count(out, "\n") != 4 || !strings.Contains(out, "archive") || !strings.Contains(out, "0123456") {
		t.Errorf("list:\n%s", out)
	}
	out, _, _ = run(t, dir, "backup", "--list", "--json")
	var doc struct {
		Snapshots []struct {
			ID       string `json:"id"`
			Complete bool   `json:"complete"`
			Linked   int    `json:"linked"`
		} `json:"snapshots"`
	}
	if err := json.Unmarshal([]byte(out), &doc); err != nil || len(doc.Snapshots) != 3 || doc.Snapshots[1].Linked != 3 {
		t.Errorf("json list: %v\n%s", err, out)
	}

	out, _, code = run(t, dir, "backup", "--prune", "--keep", "1")
	if code != 0 || len(snapshots(t, dir)) != 1 || !strings.Contains(out, "Removed 2 snapshots") {
		t.Errorf("prune: %d\n%s", code, out)
	}
	if got, _ := os.ReadFile(filepath.Join(dir, ".hoist", "snapshots", ".gitignore")); !strings.Contains(string(got), "*") {
		t.Error("snapshot folder lacks its .gitignore")
	}
}

func TestBackupWithFailuresIsKeptButIncomplete(t *testing.T) {
	t.Parallel()
	dir := project(t, "")
	f := &remotetest.Faults{Client: remotetest.NewMem(siteServer()), OnDownload: remotetest.FailOn("a.jpg")}
	fakeServerClient(t, f)
	out, errOut, code := run(t, dir, "backup", "--json")
	if code != exitFailure {
		t.Fatalf("code %d\n%s\n%s", code, out, errOut)
	}
	var doc struct {
		Result   string `json:"result"`
		Snapshot struct {
			Complete bool     `json:"complete"`
			Errors   []string `json:"errors"`
		} `json:"snapshot"`
	}
	if err := json.Unmarshal([]byte(out), &doc); err != nil || doc.Result != "incomplete" || doc.Snapshot.Complete || len(doc.Snapshot.Errors) != 1 {
		t.Errorf("json: %v\n%s", err, out)
	}
	_, errOut, code = run(t, dir, "restore", "--dry-run")
	if code != exitUsage || !strings.Contains(errOut, "no complete snapshot") {
		t.Errorf("restore without a complete snapshot: %d %s", code, errOut)
	}
}

func TestRestorePutsTheSnapshotBackAndRollbackUndoesIt(t *testing.T) {
	t.Parallel()
	dir := project(t, "staging")
	mem := fakeServer(t, siteServer())
	if out, errOut, code := run(t, dir, "backup"); code != 0 {
		t.Fatalf("backup %d\n%s\n%s", code, out, errOut)
	}
	// Someone breaks the site and deploys something else.
	_ = mem.Upload(context.Background(), strings.NewReader("broken"), "/www/index.php")
	_ = mem.Remove(context.Background(), "/www/.htaccess")
	_ = mem.Upload(context.Background(), strings.NewReader("evil"), "/www/shell.php")
	_ = mem.Upload(context.Background(), strings.NewReader(`{"schema":1,"commit":"fedcba9876543210fedcba9876543210fedcba98","target":"web"}`), "/www/.hoist/deployed.json")

	out, _, code := run(t, dir, "restore", "--dry-run", "--delete")
	if code != 0 || !strings.Contains(out, "shell.php") || !strings.Contains(out, "Dry run") || mustGet(t, mem, "/www/index.php") != "broken" {
		t.Fatalf("dry run %d\n%s", code, out)
	}
	out, errOut, code := run(t, dir, "restore", "--yes")
	if code != 0 {
		t.Fatalf("restore %d\n%s\n%s", code, out, errOut)
	}
	if mustGet(t, mem, "/www/index.php") != "v1" || mustGet(t, mem, "/www/.htaccess") != "Deny from all" {
		t.Error("files not restored")
	}
	if _, ok := mem.Get("/www/shell.php"); !ok {
		t.Error("without --delete, extra files stay")
	}
	if got := mustGet(t, mem, "/www/.hoist/deployed.json"); !sameJSON([]byte(got), []byte(testMarker)) || !strings.HasPrefix(got, "{\n  \"schema\"") {
		t.Errorf("full restore should put back the marker:\n%s", mustGet(t, mem, "/www/.hoist/deployed.json"))
	}

	out, errOut, code = run(t, dir, "restore", "--yes", "--delete", "--json")
	if code != 0 {
		t.Fatalf("restore --delete %d\n%s\n%s", code, out, errOut)
	}
	if _, ok := mem.Get("/www/shell.php"); ok {
		t.Error("--delete should remove files that are not in the snapshot")
	}
	if _, ok := mem.Get("/www/wp-content/cache/page.html"); !ok {
		t.Error("the snapshot has the cache; it must stay")
	}
	var doc struct {
		Command  string `json:"command"`
		Result   string `json:"result"`
		Snapshot string `json:"snapshot"`
		Deletes  []struct{ Path string }
	}
	if err := json.Unmarshal([]byte(out), &doc); err != nil || doc.Command != "restore" || doc.Result != "complete" || doc.Snapshot == "" || len(doc.Deletes) != 1 {
		t.Errorf("json: %v\n%s", err, out)
	}

	out, _, _ = run(t, dir, "rollback", "--list")
	if !strings.Contains(out, "restore") || !strings.Contains(out, "restored "+doc.Snapshot) {
		t.Errorf("rollback list:\n%s", out)
	}
	out, errOut, code = run(t, dir, "rollback", "--yes")
	if code != 0 {
		t.Fatalf("rollback %d\n%s\n%s", code, out, errOut)
	}
	if mustGet(t, mem, "/www/shell.php") != "evil" {
		t.Error("rolling back the --delete restore should bring shell.php back")
	}
}

func TestPartialRestoreLeavesTheMarker(t *testing.T) {
	t.Parallel()
	dir := project(t, "staging")
	mem := fakeServer(t, siteServer())
	if _, _, code := run(t, dir, "backup"); code != 0 {
		t.Fatal(code)
	}
	newer := `{"schema":1,"commit":"fedcba9876543210fedcba9876543210fedcba98","target":"web"}`
	_ = mem.Upload(context.Background(), strings.NewReader(newer), "/www/.hoist/deployed.json")
	_ = mem.Upload(context.Background(), strings.NewReader("x"), "/www/sub dir/grüße.txt")
	_ = mem.Upload(context.Background(), strings.NewReader("y"), "/www/index.php")
	out, errOut, code := run(t, dir, "restore", "--yes", "sub dir")
	if code != 0 {
		t.Fatalf("%d\n%s\n%s", code, out, errOut)
	}
	if mustGet(t, mem, "/www/sub dir/grüße.txt") != "hallo" || mustGet(t, mem, "/www/index.php") != "y" {
		t.Error("only sub dir should be restored")
	}
	if mustGet(t, mem, "/www/.hoist/deployed.json") != newer {
		t.Error("a partial restore must not touch the marker")
	}
	b, err := deploy.Backups{Dir: filepath.Join(dir, ".hoist", "backups")}.Latest("web")
	if err != nil || b.Kind != deploy.KindRestore || b.WroteMarker {
		t.Errorf("backup %+v, %v", b, err)
	}
}

func TestRestoreRefusesLiveWithoutConfirmation(t *testing.T) {
	t.Parallel()
	dir := project(t, "")
	fakeServer(t, siteServer())
	if _, _, code := run(t, dir, "backup"); code != 0 {
		t.Fatal(code)
	}
	_, errOut, code := run(t, dir, "restore", "--yes")
	if code != exitUsage || !strings.Contains(errOut, "hoist restore --plan") {
		t.Errorf("%d %s", code, errOut)
	}
}

func TestRestoreFindsCaseCollidingFiles(t *testing.T) {
	t.Parallel()
	dir := project(t, "staging")
	mem := fakeServer(t, map[string]string{"/www/Readme.txt": "upper", "/www/readme.txt": "lower"})
	if out, errOut, code := run(t, dir, "backup"); code != 0 {
		t.Fatalf("backup %d\n%s\n%s", code, out, errOut)
	}
	m := snapshots(t, dir)[0]
	if f, _ := m.File("readme.txt"); !strings.HasPrefix(f.Stored, "case/") {
		t.Fatalf("manifest entry %+v", f)
	}
	_ = mem.Upload(context.Background(), strings.NewReader("broken"), "/www/Readme.txt")
	_ = mem.Upload(context.Background(), strings.NewReader("broken"), "/www/readme.txt")
	if out, errOut, code := run(t, dir, "restore", "--yes"); code != 0 {
		t.Fatalf("restore %d\n%s\n%s", code, out, errOut)
	}
	if mustGet(t, mem, "/www/Readme.txt") != "upper" || mustGet(t, mem, "/www/readme.txt") != "lower" {
		t.Errorf("restored %q and %q", mustGet(t, mem, "/www/Readme.txt"), mustGet(t, mem, "/www/readme.txt"))
	}
}

// sameJSON compares ignoring layout.
func sameJSON(a, b []byte) bool {
	var ca, cb bytes.Buffer
	if json.Compact(&ca, a) != nil || json.Compact(&cb, b) != nil {
		return bytes.Equal(bytes.TrimSpace(a), bytes.TrimSpace(b))
	}
	return bytes.Equal(ca.Bytes(), cb.Bytes())
}
