package cmd

import (
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/rasalas/hoist/internal/deploy"
	"github.com/rasalas/hoist/internal/remote/remotetest"
)

func asideOf(mem *remotetest.ShellMem) string {
	for d := range mem.Dirs {
		if strings.HasPrefix(d, "public_html.hoist-old-") && !strings.Contains(d, "/") {
			return d
		}
	}
	return ""
}

func TestDocrootConversionAndRollback(t *testing.T) {
	t.Parallel()
	dir, mem, _, id := liveReleaseProject(t, "docroot = \"~/public_html\"\n",
		map[string]string{"public_html/index.html": "old site", "public_html/uploads/a.jpg": "jpg"})
	out, errOut, code := run(t, dir, "status")
	if code != 0 || !strings.Contains(out, "docroot ~/public_html is still a folder") {
		t.Fatalf("status %d\n%s\n%s", code, out, errOut)
	}
	out, errOut, code = run(t, dir, "docroot", "--yes")
	if code != 0 {
		t.Fatalf("code %d\n%s\n%s", code, out, errOut)
	}
	backup := regexp.MustCompile(`undo with hoist rollback (\S+)`).FindStringSubmatch(out)
	if backup == nil {
		t.Fatalf("no backup id:\n%s", out)
	}
	for _, want := range []string{"becomes a link to /www/current", "not in the live release, no longer served: index.html, uploads/", "serves release " + id, "undo with hoist rollback"} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
	if l, ok := mem.Link("public_html"); !ok || l != "/www/current" {
		t.Fatalf("public_html link %q %v", l, ok)
	}
	aside := asideOf(mem)
	if aside == "" || mustGet(t, mem.Mem, aside+"/index.html") != "old site" {
		t.Fatalf("old folder not kept: %v", mem.Paths())
	}
	if got := mustGet(t, mem.Mem, "public_html/index.php"); got != "v2" {
		t.Errorf("served index.php %q", got)
	}
	if out, _, code := run(t, dir, "status"); code != 0 || !strings.Contains(out, "docroot ~/public_html → /www/current") {
		t.Errorf("status after:\n%s", out)
	}
	if out, _, code := run(t, dir, "docroot", "--yes"); code != 0 || !strings.Contains(out, "already links to the live release") {
		t.Errorf("second run %d:\n%s", code, out)
	}

	backups := deploy.Backups{Dir: filepath.Join(dir, ".hoist/backups")}
	m, err := backups.Load(backup[1])
	if err != nil || m.Kind != deploy.KindDocroot || m.Docroot == nil || m.Docroot.Aside != aside {
		t.Fatalf("manifest %+v %v", m, err)
	}
	out, errOut, code = run(t, dir, "rollback", m.ID, "--yes")
	if code != 0 || !strings.Contains(out, "is a folder again") {
		t.Fatalf("rollback %d\n%s\n%s", code, out, errOut)
	}
	if _, ok := mem.Link("public_html"); ok || mustGet(t, mem.Mem, "public_html/index.html") != "old site" || asideOf(mem) != "" {
		t.Errorf("not restored: %v", mem.Paths())
	}
	if m, _ := backups.Load(m.ID); m.RolledBackBy == "" {
		t.Error("backup not marked as rolled back")
	}
	if _, errOut, code := run(t, dir, "rollback", m.ID, "--yes"); code != exitUsage || !strings.Contains(errOut, "already rolled back") {
		t.Errorf("second rollback %d %s", code, errOut)
	}

	// Converted again, hoist clean keeps the old folder unless asked.
	if _, errOut, code := run(t, dir, "docroot", "--yes"); code != 0 {
		t.Fatal(errOut)
	}
	aside = asideOf(mem)
	out, errOut, code = run(t, dir, "clean", "--yes")
	if code != 0 || !strings.Contains(out, "kept "+aside+"/") || !strings.Contains(out, "--old-docroot removes it") || asideOf(mem) != aside {
		t.Fatalf("clean without the flag %d %q\n%s\n%s", code, aside, out, errOut)
	}
	out, errOut, code = run(t, dir, "clean", "--old-docroot", "--yes")
	if code != 0 || !strings.Contains(out, "hoist rollback of the docroot change cannot put it back") || asideOf(mem) != "" {
		t.Fatalf("clean %d %q\n%s\n%s", code, aside, out, errOut)
	}
	if l, ok := mem.Link("public_html"); !ok || l != "/www/current" {
		t.Errorf("clean touched the docroot link")
	}
}

func TestDocrootRefusals(t *testing.T) {
	t.Parallel()
	dir := sshProject(t, "docroot = \"~/public_html\"\n")
	releaseServer(t, map[string]string{"public_html/index.html": "old"})
	if _, errOut, code := run(t, dir, "docroot", "--yes"); code != exitUsage || !strings.Contains(errOut, "no release is live") {
		t.Errorf("no release: %d %s", code, errOut)
	}
	dir = sshProject(t, "strategy = \"filephase\"\n")
	releaseServer(t, nil)
	if _, errOut, code := run(t, dir, "docroot", "--yes"); code != exitUsage || !strings.Contains(errOut, "deploys in place") {
		t.Errorf("filephase: %d %s", code, errOut)
	}
	dir, _, _, _ = liveReleaseProject(t, "", nil)
	if _, errOut, code := run(t, dir, "docroot", "--yes"); code != exitUsage || !strings.Contains(errOut, "has no docroot") {
		t.Errorf("no docroot: %d %s", code, errOut)
	}
}

func TestDocrootPlanApplyAndDrift(t *testing.T) {
	t.Parallel()
	dir, mem, _, _ := liveReleaseProject(t, "docroot = \"~/public_html\"\n", map[string]string{"public_html/index.html": "old"})
	out, errOut, code := run(t, dir, "docroot", "--plan")
	id := regexp.MustCompile(`--apply ([0-9a-f]{8})`).FindStringSubmatch(out)
	if code != 0 || id == nil {
		t.Fatalf("%d\n%s\n%s", code, out, errOut)
	}
	if _, ok := mem.Link("public_html"); ok {
		t.Fatal("--plan changed the server")
	}
	mem.Remove(t.Context(), "public_html/index.html")
	delete(mem.Dirs, "public_html")
	if out, errOut, code := run(t, dir, "docroot", "--apply", id[1]); code != exitDrift || !strings.Contains(out+errOut, "the docroot is missing now, the plan saw dir") {
		t.Errorf("drift: %d %s", code, errOut)
	}
}
