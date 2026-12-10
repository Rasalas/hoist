package cmd

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rasalas/hoist/internal/meta"
	"github.com/rasalas/hoist/internal/remote/remotetest"
)

// liveReleaseProject pushes a first release of sshProject(extra) and returns its id.
func liveReleaseProject(t *testing.T, extra string, files map[string]string) (string, *remotetest.ShellMem, *remotetest.Shell, string) {
	t.Helper()
	dir := sshProject(t, extra)
	mem, sh := releaseServer(t, files)
	if out, errOut, code := run(t, dir, "push", "--yes"); code != 0 {
		t.Fatalf("first push %d\n%s\n%s", code, out, errOut)
	}
	return dir, mem, sh, currentRelease(t, mem)
}

func TestReleaseStatus(t *testing.T) {
	t.Parallel()
	dir, _, _, id := liveReleaseProject(t, "shared = [\".env\"]\n[targets.web.tasks]\nafter_switch = [\"warm\"]\n[tasks.warm]\nrun = \"warm\"\n",
		map[string]string{"/www/shared/.env": "K=v"})
	commitChange(t, dir, "index.php", "v3")
	out, errOut, code := run(t, dir, "status")
	if code != 0 {
		t.Fatalf("code %d\n%s\n%s", code, out, errOut)
	}
	for _, want := range []string{"live release " + id, "index.php", "tasks  after_switch: warm", "a push builds a whole new release"} {
		if !strings.Contains(out, want) {
			t.Errorf("status lacks %q:\n%s", want, out)
		}
	}
	out, _, code = run(t, dir, "status", "--json")
	var doc struct {
		Release       string
		ReleaseRecord *meta.ReleaseRecord `json:"release_record"`
		Tasks         map[string][]string
		Uploads       []struct{ Path string }
	}
	if err := json.Unmarshal([]byte(out), &doc); err != nil || code != 0 {
		t.Fatalf("%v %d\n%s", err, code, out)
	}
	if doc.Release != id || doc.ReleaseRecord == nil || doc.ReleaseRecord.ID != id || strings.Join(doc.Tasks["after_switch"], ",") != "warm" ||
		len(doc.Uploads) != 1 || doc.Uploads[0].Path != "index.php" {
		t.Errorf("%+v\n%s", doc, out)
	}
}

func TestReleaseVerifyByChecksum(t *testing.T) {
	t.Parallel()
	dir, mem, _, id := liveReleaseProject(t, "shared = [\".env\", \"storage/\"]\n", map[string]string{"/www/shared/.env": "K=v"})
	out, errOut, code := run(t, dir, "verify", "--extra")
	if code != 0 || !strings.Contains(out, "release "+id) || !strings.Contains(out, "no extra files") {
		t.Fatalf("code %d\n%s\n%s", code, out, errOut)
	}
	if !hasCommand(mem, "sha256sum -c --quiet") {
		t.Errorf("no remote checksum run: %q", mem.Commands)
	}
	// A hot edit and a file only on the server.
	mem.Put("/www/releases/"+id+"/index.php", "hacked")
	mem.Put("/www/releases/"+id+"/shell.php", "x")
	mem.Put("/www/shared/storage/log.txt", "ignored: shared")
	out, errOut, code = run(t, dir, "verify", "--extra", "--json")
	var doc struct {
		Result   string
		Problems []struct{ Path, Status string }
		Extra    []struct{ Path string }
	}
	if err := json.Unmarshal([]byte(out), &doc); err != nil || code != 3 {
		t.Fatalf("%v %d\n%s\n%s", err, code, out, errOut)
	}
	if len(doc.Problems) != 1 || doc.Problems[0].Path != "index.php" || doc.Problems[0].Status != "differs" ||
		len(doc.Extra) != 1 || doc.Extra[0].Path != "shell.php" {
		t.Errorf("%+v", doc)
	}
}

func TestReleaseVerifyWithoutLiveRelease(t *testing.T) {
	t.Parallel()
	dir := sshProject(t, "")
	releaseServer(t, nil)
	if _, errOut, code := run(t, dir, "verify"); code != 2 || !strings.Contains(errOut, "no release is live") {
		t.Errorf("code %d\n%s", code, errOut)
	}
}

func TestReleaseMarkRecordsTheRelease(t *testing.T) {
	t.Parallel()
	dir, mem, sh, id := liveReleaseProject(t, "[targets.web.tasks]\nafter_switch = [\"warm\"]\n[tasks.warm]\nrun = \"warm\"\n", nil)
	if err := mem.Remove(t.Context(), "/www/.hoist/deployed.json"); err != nil {
		t.Fatal(err)
	}
	out, errOut, code := run(t, dir, "mark", "--yes")
	if code != 0 {
		t.Fatalf("code %d\n%s\n%s", code, out, errOut)
	}
	m := releaseMarker(t, mem)
	if m.Release != id || m.Mark != "verified" {
		t.Errorf("marker %+v", m)
	}
	// A rollback of the mark restores the marker without running tasks.
	tasks := len(sh.Tasks)
	if _, errOut, code := run(t, dir, "rollback", m.Backup, "--yes"); code != 0 {
		t.Fatalf("rollback %d\n%s", code, errOut)
	}
	if _, ok := mem.Get("/www/.hoist/deployed.json"); ok || len(sh.Tasks) != tasks || currentRelease(t, mem) != id {
		t.Errorf("rollback of mark: marker kept %v, tasks %d", ok, len(sh.Tasks)-tasks)
	}
}

func hasCommand(mem *remotetest.ShellMem, cmd string) bool {
	for _, c := range mem.Commands {
		if c == cmd {
			return true
		}
	}
	return false
}

func TestReleaseEditShared(t *testing.T) {
	t.Parallel()
	dir, mem, _, id := liveReleaseProject(t, "shared = [\".env\"]\n", map[string]string{"/www/shared/.env": "K=v\n"})
	editEnv(t, `echo "DEBUG=0" >> "$1"`)
	out, errOut, code := run(t, dir, "--plain", "edit", ".env", "--yes")
	if code != 0 {
		t.Fatalf("code %d\n%s\n%s", code, out, errOut)
	}
	if got := mustGet(t, mem.Mem, "/www/shared/.env"); got != "K=v\nDEBUG=0\n" {
		t.Errorf("shared .env = %q", got)
	}
	if l, ok := mem.Link("/www/releases/" + id + "/.env"); !ok || l != "../../shared/.env" || currentRelease(t, mem) != id {
		t.Errorf("link %q %v, current %s", l, ok, currentRelease(t, mem))
	}
	if !strings.Contains(out, "shared/.env") {
		t.Errorf("plan does not name shared/.env:\n%s", out)
	}
	// hoist rollback undoes the edit in shared/.
	if _, errOut, code := run(t, dir, "rollback", lastBackup(t, dir), "--yes"); code != 0 {
		t.Fatalf("rollback %d\n%s", code, errOut)
	}
	if got := mustGet(t, mem.Mem, "/www/shared/.env"); got != "K=v\n" || currentRelease(t, mem) != id {
		t.Errorf("after rollback: %q, current %s", got, currentRelease(t, mem))
	}
}

func TestReleaseEditRefusesReleaseFiles(t *testing.T) {
	t.Parallel()
	dir, mem, _, id := liveReleaseProject(t, "shared = [\".env\"]\n", map[string]string{"/www/shared/.env": "K=v\n"})
	for _, args := range [][]string{{"index.php"}, {"/www/releases/" + id + "/index.php"}, {"/www/current"}, {"index.php", "--from", "index.php"}} {
		tmp := editEnv(t, `echo x >> "$1"`)
		_, errOut, code := run(t, dir, append([]string{"--plain", "edit", "--yes"}, args...)...)
		if code != exitUsage || !strings.Contains(errOut, "do not change after a push") && !strings.Contains(errOut, "release layout") {
			t.Errorf("%v: code %d\n%s", args, code, errOut)
		}
		if l := leftovers(t, tmp); len(l) > 0 {
			t.Errorf("%v: temp folders left: %v", args, l)
		}
	}
	if got := mustGet(t, mem.Mem, "/www/current/index.php"); got != "v2" {
		t.Errorf("index.php = %q", got)
	}
}

func TestEditFromCreatesTheMissingSharedFile(t *testing.T) {
	t.Parallel()
	dir := sshProject(t, "shared = [\".env\"]\n")
	write(t, dir, ".env.example", "APP_KEY=\n")
	mem, _ := releaseServer(t, nil)
	out, errOut, code := run(t, dir, "push", "--yes")
	if code != exitUsage || !strings.Contains(out+errOut, "hoist edit .env --from .env.example") {
		t.Fatalf("push without .env: code %d\n%s", code, errOut)
	}
	editEnv(t, `sed -i.bak 's/APP_KEY=/APP_KEY=base64:x/' "$1"; rm -f "$1.bak"`)
	out, errOut, code = run(t, dir, "--plain", "edit", ".env", "--from", ".env.example", "--yes")
	if code != 0 {
		t.Fatalf("edit --from: code %d\n%s\n%s", code, out, errOut)
	}
	if got := mustGet(t, mem.Mem, "/www/shared/.env"); got != "APP_KEY=base64:x\n" {
		t.Errorf("shared .env = %q", got)
	}
	if out, errOut, code := run(t, dir, "push", "--yes"); code != 0 {
		t.Fatalf("push after edit --from: %d\n%s\n%s", code, out, errOut)
	}
	if got, _ := mem.Get("/www/current/.env"); got != "APP_KEY=base64:x\n" {
		t.Errorf(".env through the link = %q", got)
	}
}

func TestEditFromOnAFilePhaseTarget(t *testing.T) {
	t.Parallel()
	dir := project(t, "staging")
	mem := fakeServer(t, editServer())
	write(t, dir, "robots.txt.dist", "User-agent: *\n")
	editEnv(t, `true`)
	out, errOut, code := run(t, dir, "--plain", "edit", "public/robots.txt", "--from", "robots.txt.dist", "--yes")
	if code != 0 {
		t.Fatalf("code %d\n%s\n%s", code, out, errOut)
	}
	if got := mustGet(t, mem, "/www/public/robots.txt"); got != "User-agent: *\n" {
		t.Errorf("robots.txt = %q", got)
	}
	// Someone creates it meanwhile: the next --from stops as drift.
	editEnv(t, `echo more >> "$1"`)
	if _, errOut, code := run(t, dir, "--plain", "edit", "public/robots.txt", "--from", "robots.txt.dist", "--yes"); code != 0 {
		t.Fatalf("second edit --from of an existing file: %d\n%s", code, errOut)
	}
	if got := mustGet(t, mem, "/www/public/robots.txt"); got != "User-agent: *\nmore\n" {
		t.Errorf("robots.txt = %q", got)
	}
	if _, errOut, code := run(t, dir, "--plain", "edit", "--from", "robots.txt.dist", "--yes"); code != exitUsage || !strings.Contains(errOut, "--from needs the server path") {
		t.Errorf("--from without path: %d %s", code, errOut)
	}
}

func TestReleaseLsShowsLinks(t *testing.T) {
	t.Parallel()
	dir, _, _, id := liveReleaseProject(t, "shared = [\".env\"]\n", map[string]string{"/www/shared/.env": "K=v\n"})
	out, errOut, code := run(t, dir, "ls")
	if code != 0 || !strings.Contains(out, "current/ -> releases/"+id) || !strings.Contains(out, "shared/") {
		t.Errorf("code %d\n%s\n%s", code, out, errOut)
	}
	out, _, _ = run(t, dir, "ls", "current")
	if !strings.Contains(out, ".env -> ../../shared/.env") {
		t.Errorf("ls current:\n%s", out)
	}
}

// lastBackup is the newest backup id of the project.
func lastBackup(t *testing.T, dir string) string {
	t.Helper()
	es, err := os.ReadDir(filepath.Join(dir, ".hoist", "backups"))
	if err != nil || len(es) == 0 {
		t.Fatalf("no backups: %v", err)
	}
	return es[len(es)-1].Name()
}

func TestReleaseBackupAndRestoreShared(t *testing.T) {
	t.Parallel()
	dir, mem, _, id := liveReleaseProject(t, "shared = [\".env\", \"storage/\"]\n",
		map[string]string{"/www/shared/.env": "K=v\n", "/www/shared/storage/app/a.txt": "a"})
	out, errOut, code := run(t, dir, "backup", "--json")
	if code != 0 {
		t.Fatalf("backup %d\n%s\n%s", code, out, errOut)
	}
	var doc struct {
		Snapshot struct {
			ID, Release string
			Paths       []string
			Files       int
		}
	}
	if err := json.Unmarshal([]byte(out), &doc); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	s := doc.Snapshot
	if s.Release != id || strings.Join(s.Paths, ",") != "shared" || s.Files != 2 {
		t.Fatalf("snapshot %+v", s)
	}
	// The server's shared data changes; restore puts it back, without touching the release or the marker.
	marker := mustGet(t, mem.Mem, "/www/.hoist/deployed.json")
	mem.Put("/www/shared/.env", "K=broken\n")
	mem.Put("/www/shared/storage/app/b.txt", "new")
	out, errOut, code = run(t, dir, "restore", s.ID, "--delete", "--yes")
	if code != 0 {
		t.Fatalf("restore %d\n%s\n%s", code, out, errOut)
	}
	if got := mustGet(t, mem.Mem, "/www/shared/.env"); got != "K=v\n" {
		t.Errorf(".env = %q", got)
	}
	if _, ok := mem.Get("/www/shared/storage/app/b.txt"); ok {
		t.Error("b.txt was not deleted")
	}
	if mustGet(t, mem.Mem, "/www/.hoist/deployed.json") != marker || currentRelease(t, mem) != id {
		t.Error("restore changed the marker or the live release")
	}
	if _, errOut, code := run(t, dir, "restore", s.ID, "index.php", "--yes"); code != exitUsage || !strings.Contains(errOut, "hoist rollback") {
		t.Errorf("restore of a release path: %d %s", code, errOut)
	}
	// --with-release copies the release too; restore still leaves it alone.
	out, errOut, code = run(t, dir, "backup", "--with-release", "--json")
	if err := json.Unmarshal([]byte(out), &doc); err != nil || code != 0 {
		t.Fatalf("%v %d\n%s\n%s", err, code, out, errOut)
	}
	if strings.Join(doc.Snapshot.Paths, ",") != "shared,releases/"+id || doc.Snapshot.Files != 3 {
		t.Errorf("with release: %+v", doc.Snapshot)
	}
	out, _, code = run(t, dir, "restore", doc.Snapshot.ID, "--dry-run")
	if code != 0 || !strings.Contains(out, "hoist rollback "+id) {
		t.Errorf("dry run %d\n%s", code, out)
	}
}
