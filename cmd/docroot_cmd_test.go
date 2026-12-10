package cmd

import (
	"errors"
	"maps"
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

	// Converted again, hoist clean keeps the old folder and names --remove-old.
	if _, errOut, code := run(t, dir, "docroot", "--yes"); code != 0 {
		t.Fatal(errOut)
	}
	aside = asideOf(mem)
	out, errOut, code = run(t, dir, "clean", "--yes")
	if code != 0 || !strings.Contains(out, "kept "+aside+"/") || !strings.Contains(out, "hoist docroot --remove-old removes it") || asideOf(mem) != aside {
		t.Fatalf("clean %d %q\n%s\n%s", code, aside, out, errOut)
	}
	if _, _, code := run(t, dir, "clean", "--old-docroot", "--yes"); code != exitUsage || asideOf(mem) != aside {
		t.Errorf("clean --old-docroot %d", code)
	}
}

// typing makes the run's terminal answer each line prompt in turn.
func typing(t *testing.T, answers ...string) {
	t.Helper()
	rt := testRuntime(t)
	rt.StdinTTY, rt.StdoutTTY = true, true
	rt.Line = func(q string) (string, error) {
		if len(answers) == 0 {
			t.Errorf("unexpected prompt %q", q)
			return "", errors.New("no answer")
		}
		a := answers[0]
		answers = answers[1:]
		return a, nil
	}
}

// removeOldProject converts the docroot of a live release whose old folder
// holds old: index.php is the release's, uploads/a.jpg is in shared/.
func removeOldProject(t *testing.T, old map[string]string) (string, *remotetest.ShellMem, string) {
	t.Helper()
	files := map[string]string{"/www/shared/uploads/a.jpg": "jpg", "public_html/index.php": "v2", "public_html/uploads/a.jpg": "jpg"}
	maps.Copy(files, old)
	dir, mem, _, _ := liveReleaseProject(t, "docroot = \"~/public_html\"\nshared = [\"uploads/\"]\n", files)
	if _, errOut, code := run(t, dir, "docroot", "--yes"); code != 0 {
		t.Fatal(errOut)
	}
	return dir, mem, asideOf(mem)
}

func TestDocrootRemoveOld(t *testing.T) {
	t.Parallel()
	dir, mem, aside := removeOldProject(t, nil)
	// Only a person: no terminal, --yes and --plan are refused.
	for _, args := range [][]string{{}, {"--yes"}, {"--plan"}} {
		_, errOut, code := run(t, dir, append([]string{"docroot", "--remove-old"}, args...)...)
		if code != exitUsage || asideOf(mem) != aside {
			t.Errorf("%v: %d %s", args, code, errOut)
		}
	}
	typing(t, "public_html")
	out, errOut, code := run(t, dir, "docroot", "--remove-old")
	if code != exitUsage || !strings.Contains(errOut, "did not match") || asideOf(mem) != aside {
		t.Fatalf("wrong name: %d\n%s\n%s", code, out, errOut)
	}
	for _, want := range []string{"every file is in release", "compared by checksum on the server", "can no longer put the old folder back"} {
		if !strings.Contains(out, want) {
			t.Errorf("plan lacks %q:\n%s", want, out)
		}
	}
	typing(t, aside)
	out, errOut, code = run(t, dir, "docroot", "--remove-old")
	if code != 0 || asideOf(mem) != "" {
		t.Fatalf("right name: %d\n%s\n%s", code, out, errOut)
	}
	for _, p := range mem.Paths() {
		if strings.Contains(p, "hoist-old") {
			t.Errorf("left on the server: %s", p)
		}
	}
	if l, ok := mem.Link("public_html"); !ok || l != "/www/current" {
		t.Error("the docroot link changed")
	}
	id := regexp.MustCompile(`backup (\S+) `).FindStringSubmatch(out)
	backups := deploy.Backups{Dir: filepath.Join(dir, ".hoist/backups")}
	if id == nil {
		t.Fatalf("no backup:\n%s", out)
	}
	if m, err := backups.Load(id[1]); err != nil || m.Kind != deploy.KindDocrootRemoval || m.Docroot == nil || m.Docroot.Aside != aside {
		t.Fatalf("manifest %+v %v", m, err)
	}
	if _, errOut, code := run(t, dir, "rollback", id[1], "--yes"); code != exitUsage || !strings.Contains(errOut, "cannot be rolled back") {
		t.Errorf("rollback of the removal: %d %s", code, errOut)
	}
	ms, _ := backups.List("web")
	for _, m := range ms {
		if m.Kind == deploy.KindDocroot {
			if _, errOut, code := run(t, dir, "rollback", m.ID, "--yes"); code != exitUsage || !strings.Contains(errOut, "--remove-old may have removed it") {
				t.Errorf("rollback of the conversion: %d %s", code, errOut)
			}
		}
	}
}

func TestDocrootRemoveOldRefusesToLoseFiles(t *testing.T) {
	t.Parallel()
	dir, mem, aside := removeOldProject(t, map[string]string{
		"public_html/index.php":            "edited on the server",
		"public_html/uploads/2019/b.jpg":   "never moved",
		"public_html/uploads/2019/c.jpg":   "never moved",
		"public_html/sitemap.xml":          "generated",
		"public_html/.hoist/deployed.json": "{}",
	})
	typing(t)
	out, errOut, code := run(t, dir, "docroot", "--remove-old")
	if code != exitDrift || asideOf(mem) != aside {
		t.Fatalf("%d\n%s\n%s", code, out, errOut)
	}
	for _, want := range []string{"3 files in neither release", "uploads/ 2, (top level) 1", "uploads/2019/b.jpg", "1 file with other content", "index.php", "4 files in " + aside + " exist nowhere else", "--force"} {
		if !strings.Contains(out+errOut, want) {
			t.Errorf("output lacks %q:\n%s\n%s", want, out, errOut)
		}
	}
	typing(t, aside)
	out, errOut, code = run(t, dir, "docroot", "--remove-old", "--force")
	if code != 0 || asideOf(mem) != "" || !strings.Contains(out, "--force: they are removed too") {
		t.Fatalf("--force: %d\n%s\n%s", code, out, errOut)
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
