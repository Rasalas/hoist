package cmd

import (
	"encoding/json"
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
