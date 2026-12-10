package cmd

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/rasalas/hoist/internal/meta"
	"github.com/rasalas/hoist/internal/remote"
	"github.com/rasalas/hoist/internal/remote/remotetest"
	"github.com/rasalas/hoist/internal/task"
)

// releaseServer serves a release target from memory; files are put on the server first.
func releaseServer(t *testing.T, files map[string]string) (*remotetest.ShellMem, *remotetest.Shell) {
	t.Helper()
	mem := remotetest.NewShellMem(files)
	sh := remotetest.NewShell(mem)
	testRuntime(t).Dial = func(context.Context, remote.Options) (remote.Client, error) { return mem, nil }
	return mem, sh
}

func currentRelease(t *testing.T, mem *remotetest.ShellMem) string {
	t.Helper()
	l, ok := mem.Link("/www/current")
	if !ok {
		return ""
	}
	return strings.TrimPrefix(l, "releases/")
}

func releaseMarker(t *testing.T, mem *remotetest.ShellMem) *meta.Marker {
	t.Helper()
	m, err := meta.ParseMarker([]byte(mustGet(t, mem.Mem, "/www/.hoist/deployed.json")))
	if err != nil {
		t.Fatal(err)
	}
	return m
}

// pointAt switches current to release id, as another run would.
func pointAt(t *testing.T, mem *remotetest.ShellMem, id string) {
	t.Helper()
	ctx := context.Background()
	if err := mem.Symlink(ctx, "releases/"+id, "/www/.current.tmp"); err != nil {
		t.Fatal(err)
	}
	if err := mem.PosixRename(ctx, "/www/.current.tmp", "/www/current"); err != nil {
		t.Fatal(err)
	}
}

func commitChange(t *testing.T, dir, name, body string) {
	t.Helper()
	write(t, dir, name, body)
	git(t, dir, "add", "-A", name)
	git(t, dir, "commit", "-qm", "change "+name)
}

func TestReleasePushRunsTasksAndLinksShared(t *testing.T) {
	t.Parallel()
	dir := sshProject(t, "shared = [\".env\", \"storage/\"]\n[targets.web.tasks]\nbefore_switch = [\"migrate\"]\nafter_switch = [\"warm\"]\n"+
		"[tasks.migrate]\nrun = \"php artisan migrate --force\"\ndestructive = true\n[tasks.warm]\nrun = \"php artisan optimize\"\n")
	mem, sh := releaseServer(t, map[string]string{"/www/shared/.env": "APP_KEY=x"})
	out, errOut, code := run(t, dir, "push", "--yes")
	if code != 0 {
		t.Fatalf("code %d\n%s\n%s", code, out, errOut)
	}
	id := currentRelease(t, mem)
	if !meta.IsReleaseID(id) || strings.HasSuffix(id, "-wip") {
		t.Fatalf("current -> %q", id)
	}
	if got := mustGet(t, mem.Mem, "/www/current/index.php"); got != "v2" {
		t.Errorf("index.php = %q", got)
	}
	if _, ok := mem.Get("/www/current/old.php"); ok {
		t.Error("old.php is not in HEAD and must not be in the release")
	}
	if got, _ := mem.Get("/www/current/.env"); got != "APP_KEY=x" {
		t.Errorf(".env through the shared link: %q", got)
	}
	if m := releaseMarker(t, mem); m.Release != id || m.Uncommitted {
		t.Errorf("marker %+v", m)
	}
	if got := sh.TaskCommands(); strings.Join(got, "|") != "php artisan migrate --force|php artisan optimize" {
		t.Errorf("tasks %q", got)
	}
	for _, c := range sh.Tasks {
		if c.Dir != "/www/releases/"+id || c.Env["HOIST_RELEASE_ID"] != id || c.Env["HOIST_TARGET"] != "web" {
			t.Errorf("task %+v", c)
		}
	}
	all := out + errOut
	for _, want := range []string{"migrate", "mutates database", "Release " + id + " is live"} {
		if !strings.Contains(all, want) {
			t.Errorf("output lacks %q:\n%s", want, all)
		}
	}
	// Nothing changed: the next push has nothing to do.
	out, errOut, code = run(t, dir, "push", "--yes")
	if code != 0 || !strings.Contains(out+errOut, "Nothing to hoist") || currentRelease(t, mem) != id {
		t.Errorf("second push: code %d\n%s\n%s", code, out, errOut)
	}
}

func TestReleasePushJSON(t *testing.T) {
	t.Parallel()
	dir := sshProject(t, "[targets.web.tasks]\nafter_switch = [\"warm\"]\n[tasks.warm]\nrun = \"warm-cache\"\n")
	mem, sh := releaseServer(t, nil)
	sh.Task = func(cmd, dir string, env map[string]string, out io.Writer) int { fmt.Fprintln(out, "warmed"); return 0 }
	out, errOut, code := run(t, dir, "push", "--yes", "--json")
	if code != 0 {
		t.Fatalf("code %d\n%s\n%s", code, out, errOut)
	}
	var doc struct {
		Result, Release string
		PreviousRelease string `json:"previous_release"`
		Tasks           []task.Result
	}
	if err := json.Unmarshal([]byte(out), &doc); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if doc.Result != "complete" || doc.Release != currentRelease(t, mem) || doc.PreviousRelease != "" ||
		len(doc.Tasks) != 1 || doc.Tasks[0].Status != task.Done || len(doc.Tasks[0].Tail) != 1 || doc.Tasks[0].Tail[0] != "warmed" {
		t.Errorf("%+v\n%s", doc, out)
	}
}

func TestReleaseBeforeSwitchFailureLeavesTheLiveRelease(t *testing.T) {
	t.Parallel()
	dir := sshProject(t, "[targets.web.tasks]\nbefore_switch = [\"check\"]\n[tasks.check]\nrun = \"check-db\"\n")
	mem, sh := releaseServer(t, nil)
	if _, errOut, code := run(t, dir, "push", "--yes"); code != 0 {
		t.Fatalf("first push %d: %s", code, errOut)
	}
	live := currentRelease(t, mem)
	commitChange(t, dir, "index.php", "v3")
	sh.Task = func(string, string, map[string]string, io.Writer) int { return 1 }
	out, errOut, code := run(t, dir, "push", "--yes")
	if code != 1 || currentRelease(t, mem) != live {
		t.Fatalf("code %d current %s\n%s\n%s", code, currentRelease(t, mem), out, errOut)
	}
	if all := out + errOut; !strings.Contains(all, "check failed") || !strings.Contains(all, "the live release was not touched") {
		t.Errorf("output:\n%s", all)
	}
	for _, p := range mem.Paths() {
		if strings.HasPrefix(p, "/www/releases/") && !strings.HasPrefix(p, "/www/releases/"+live) {
			t.Errorf("the failed release is left: %s", p)
		}
	}
}

func TestReleaseAfterSwitchFailureIsExit4(t *testing.T) {
	t.Parallel()
	dir := sshProject(t, "[targets.web.tasks]\nafter_switch = [\"warm\", \"notify\"]\n[tasks.warm]\nrun = \"warm\"\n[tasks.notify]\nrun = \"notify\"\n")
	mem, sh := releaseServer(t, nil)
	sh.Task = func(cmd, _ string, _ map[string]string, out io.Writer) int {
		if cmd == "warm" {
			fmt.Fprintln(out, "cache is broken")
			return 3
		}
		return 0
	}
	out, errOut, code := run(t, dir, "push", "--yes")
	if code != 4 {
		t.Fatalf("code %d\n%s\n%s", code, out, errOut)
	}
	if id := currentRelease(t, mem); id == "" || releaseMarker(t, mem).Release != id {
		t.Errorf("the release must be live with its marker: %q", id)
	}
	if got := sh.TaskCommands(); len(got) != 1 {
		t.Errorf("the remaining tasks must not run: %q", got)
	}
	if all := out + errOut; !strings.Contains(all, "cache is broken") || !strings.Contains(all, "notify skipped") {
		t.Errorf("output:\n%s", all)
	}
}

func TestReleaseDirtyAndReplacingIt(t *testing.T) {
	t.Parallel()
	dir := sshProject(t, "")
	mem, _ := releaseServer(t, nil)
	write(t, dir, "index.php", "wip")
	out, errOut, code := run(t, dir, "push", "--yes", "-u")
	if code != 0 {
		t.Fatalf("code %d\n%s\n%s", code, out, errOut)
	}
	id := currentRelease(t, mem)
	if !strings.HasSuffix(id, "-wip") || mustGet(t, mem.Mem, "/www/current/index.php") != "wip" {
		t.Fatalf("dirty release %q", id)
	}
	if m := releaseMarker(t, mem); !m.Uncommitted || len(m.Overlay) != 1 {
		t.Errorf("marker %+v", m)
	}
	// Someone else pushes a clean release over it: drift without --force.
	write(t, dir, "index.php", "v2")
	out, errOut, code = run(t, dir, "push", "--yes")
	if code != 3 || currentRelease(t, mem) != id || !strings.Contains(out, "1 uncommitted file") {
		t.Fatalf("code %d\n%s\n%s", code, out, errOut)
	}
	if _, errOut, code = run(t, dir, "push", "--yes", "--force"); code != 0 || currentRelease(t, mem) == id {
		t.Fatalf("--force: code %d\n%s", code, errOut)
	}
}

func TestReleaseMissingSharedFileStops(t *testing.T) {
	t.Parallel()
	dir := sshProject(t, "shared = [\".env\"]\n")
	mem, _ := releaseServer(t, nil)
	out, errOut, code := run(t, dir, "push", "--yes")
	if code != 2 || !strings.Contains(out, "hoist edit .env --from") || currentRelease(t, mem) != "" {
		t.Errorf("code %d\n%s\n%s", code, out, errOut)
	}
}

func TestReleaseIDCollisionLeavesTheLiveReleaseAlone(t *testing.T) {
	t.Parallel()
	dir := sshProject(t, "")
	mem, _ := releaseServer(t, nil)
	at := time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)
	testRuntime(t).Now = func() time.Time { return at }
	write(t, dir, "index.php", "wip1")
	if _, errOut, code := run(t, dir, "push", "--yes", "-u"); code != 0 {
		t.Fatal(errOut)
	}
	live := currentRelease(t, mem)
	sums := mustGet(t, mem.Mem, "/www/.hoist/releases/"+live+".sha256")
	write(t, dir, "index.php", "wip2")
	out, errOut, code := run(t, dir, "push", "--yes", "-u", "--force")
	if code != 1 || !strings.Contains(out+errOut, "already exists") {
		t.Fatalf("second push in the same second: %d\n%s\n%s", code, out, errOut)
	}
	if currentRelease(t, mem) != live || mustGet(t, mem.Mem, "/www/.hoist/releases/"+live+".sha256") != sums {
		t.Error("the live release or its checksums changed")
	}
	if _, ok := mem.Get("/www/.hoist/releases/" + live + ".json"); !ok {
		t.Error("the live release lost its record")
	}
}

func TestReleaseRefusesAFolderAtCurrent(t *testing.T) {
	t.Parallel()
	dir := sshProject(t, "")
	releaseServer(t, map[string]string{"/www/current/index.php": "in place"})
	out, errOut, code := run(t, dir, "push", "--yes")
	if code != 2 || !strings.Contains(out, "docroot") || !strings.Contains(out, `strategy = "filephase"`) {
		t.Errorf("code %d\n%s\n%s", code, out, errOut)
	}
}

func TestReleaseRollbackWithoutLocalBackup(t *testing.T) {
	t.Parallel()
	dir := sshProject(t, "[targets.web.tasks]\nafter_switch = [\"warm\"]\nafter_rollback = [\"clear\"]\n[tasks.warm]\nrun = \"warm\"\n[tasks.clear]\nrun = \"clear\"\n")
	mem, sh := releaseServer(t, nil)
	if _, errOut, code := run(t, dir, "push", "--yes"); code != 0 {
		t.Fatal(errOut)
	}
	first := currentRelease(t, mem)
	firstMarker := releaseMarker(t, mem)
	commitChange(t, dir, "index.php", "v3")
	if _, errOut, code := run(t, dir, "push", "--yes"); code != 0 {
		t.Fatal(errOut)
	}
	if err := os.RemoveAll(filepath.Join(dir, ".hoist", "backups")); err != nil {
		t.Fatal(err)
	}
	out, errOut, code := run(t, dir, "rollback", "--yes")
	if code != 0 {
		t.Fatalf("code %d\n%s\n%s", code, out, errOut)
	}
	if currentRelease(t, mem) != first || mustGet(t, mem.Mem, "/www/current/index.php") != "v2" {
		t.Errorf("current -> %s", currentRelease(t, mem))
	}
	if m := releaseMarker(t, mem); m.Release != first || m.Commit != firstMarker.Commit {
		t.Errorf("marker %+v", m)
	}
	if got := sh.TaskCommands(); got[len(got)-1] != "clear" {
		t.Errorf("after_rollback did not run: %q", got)
	}
}

func TestReleasePlanApply(t *testing.T) {
	t.Parallel()
	dir := sshProject(t, "")
	mem, _ := releaseServer(t, nil)
	var ids []string
	for _, body := range []string{"v3", "v4"} {
		if _, errOut, code := run(t, dir, "push", "--yes"); code != 0 {
			t.Fatal(errOut)
		}
		ids = append(ids, currentRelease(t, mem))
		commitChange(t, dir, "index.php", body)
	}
	planID := func() string {
		out, errOut, code := run(t, dir, "push", "--plan", "--json")
		if code != 0 {
			t.Fatalf("plan %d: %s", code, errOut)
		}
		var doc struct{ Plan struct{ ID string } }
		_ = json.Unmarshal([]byte(out), &doc)
		if doc.Plan.ID == "" {
			t.Fatalf("no plan id:\n%s", out)
		}
		return doc.Plan.ID
	}
	// The release settings changed since the plan.
	id := planID()
	write(t, dir, ".hoist/config.toml", strings.Replace(readFile(t, dir, ".hoist/config.toml"), "remote_root", "keep_releases = 2\nremote_root", 1))
	if _, errOut, code := run(t, dir, "push", "--apply", id); code != 2 || !strings.Contains(errOut, "out of date") {
		t.Errorf("config changed: code %d\n%s", code, errOut)
	}
	// Someone switched the release since the plan.
	id = planID()
	pointAt(t, mem, ids[0])
	if out, errOut, code := run(t, dir, "push", "--apply", id); code != 3 || !strings.Contains(out, "The server changed") {
		t.Errorf("server changed: code %d\n%s\n%s", code, out, errOut)
	}
	pointAt(t, mem, ids[1])
	id = planID()
	if _, errOut, code := run(t, dir, "push", "--apply", id); code != 0 || mustGet(t, mem.Mem, "/www/current/index.php") != "v4" {
		t.Errorf("apply: code %d\n%s", code, errOut)
	}
}

func TestReleasePrune(t *testing.T) {
	t.Parallel()
	dir := sshProject(t, "keep_releases = 2\n")
	mem, _ := releaseServer(t, nil)
	var ids []string
	for i := range 3 {
		at := time.Date(2026, 12, 10, 9, i, 0, 0, time.UTC)
		testRuntime(t).Now = func() time.Time { return at }
		commitChange(t, dir, "index.php", fmt.Sprintf("r%d", i))
		if _, errOut, code := run(t, dir, "push", "--yes"); code != 0 {
			t.Fatal(errOut)
		}
		ids = append(ids, currentRelease(t, mem))
	}
	if mem.HasDir("/www/releases/"+ids[0]) || !mem.HasDir("/www/releases/"+ids[1]) || !mem.HasDir("/www/releases/"+ids[2]) {
		t.Errorf("releases %v; have %v", ids, mem.Paths())
	}
	if _, ok := mem.Get("/www/.hoist/releases/" + ids[0] + ".json"); ok {
		t.Error("the pruned release's record is left")
	}
}

func TestReleaseBuildRedactsSecrets(t *testing.T) {
	t.Parallel()
	dir := sshProject(t, "[targets.web.build]\ntasks = [\"assets\"]\ninclude = [\"/dist/\"]\nenv = { TOKEN = \"env:HOIST_TEST_TOKEN\" }\n"+
		"[tasks.assets]\nrun = \"build-assets\"\nwhere = \"local\"\n")
	write(t, dir, ".gitignore", "dist/\n")
	git(t, dir, "add", ".gitignore")
	git(t, dir, "commit", "-qm", "ignore dist")
	setenv(t, "HOIST_TEST_TOKEN", "s3cr3t-value")
	mem, _ := releaseServer(t, nil)
	var ranIn string
	testRuntime(t).RunLocal = func(_ context.Context, c task.LocalCommand) (int, error) {
		ranIn = c.Dir
		tok := ""
		for _, e := range c.Env {
			if v, ok := strings.CutPrefix(e, "TOKEN="); ok {
				tok = v
			}
		}
		fmt.Fprintln(c.Out, "using token "+tok)
		return 0, os.WriteFile(filepath.Join(c.Dir, "dist", "app.js"), []byte("built"), 0o644)
	}
	// dist/ does not exist in the checkout; the fake build creates it.
	prev := testRuntime(t).RunLocal
	testRuntime(t).RunLocal = func(ctx context.Context, c task.LocalCommand) (int, error) {
		_ = os.MkdirAll(filepath.Join(c.Dir, "dist"), 0o755)
		return prev(ctx, c)
	}
	out, errOut, code := run(t, dir, "push", "--yes", "--json")
	if code != 0 {
		t.Fatalf("code %d\n%s\n%s", code, out, errOut)
	}
	if ranIn == "" || strings.HasPrefix(ranIn, dir) {
		t.Errorf("the build must run in a clean checkout, ran in %q", ranIn)
	}
	if got := mustGet(t, mem.Mem, "/www/current/dist/app.js"); got != "built" {
		t.Errorf("build output %q", got)
	}
	if strings.Contains(out+errOut, "s3cr3t-value") || !strings.Contains(out, "using token "+task.Mask) {
		t.Errorf("secret not redacted:\n%s\n%s", out, errOut)
	}
	logs, _ := filepath.Glob(filepath.Join(dir, ".hoist", "backups", "*", "tasks", "build.log"))
	if len(logs) != 1 {
		t.Fatalf("task logs %v", logs)
	}
	st, _ := os.Stat(logs[0])
	if b, _ := os.ReadFile(logs[0]); strings.Contains(string(b), "s3cr3t-value") || st.Mode().Perm() != 0o600 {
		t.Errorf("log %v:\n%s", st.Mode(), b)
	}
}

func TestReleaseTargetsRefuseOtherCommands(t *testing.T) {
	t.Parallel()
	dir := sshProject(t, "")
	dialed := false
	testRuntime(t).Dial = func(context.Context, remote.Options) (remote.Client, error) {
		dialed = true
		return nil, fmt.Errorf("no")
	}
	for _, args := range [][]string{{"status"}, {"verify"}, {"ls"}, {"backup"}, {"clean"}, {"mark", "--yes"}, {"doctor"}} {
		_, errOut, code := run(t, dir, args...)
		if code != 2 || !strings.Contains(errOut, "does not handle release targets yet") || dialed {
			t.Errorf("%v: code %d dialed %v\n%s", args, code, dialed, errOut)
		}
	}
	if _, errOut, code := run(t, dir, "push", "--dry-run"); code != 2 || !strings.Contains(errOut, "--plan") {
		t.Errorf("dry run: code %d\n%s", code, errOut)
	}
}

func TestFilePhaseTasksOverSSH(t *testing.T) {
	t.Parallel()
	dir := sshProject(t, "strategy = \"filephase\"\n[targets.web.tasks]\nbefore_switch = [\"check\"]\nafter_switch = [\"warm\"]\n"+
		"[tasks.check]\nrun = \"check\"\n[tasks.warm]\nrun = \"warm\"\n")
	mem := remotetest.NewShellMem(atBase())
	sh := remotetest.NewShell(mem)
	testRuntime(t).Dial = func(context.Context, remote.Options) (remote.Client, error) { return mem, nil }
	sh.Task = func(cmd, _ string, _ map[string]string, _ io.Writer) int {
		if cmd == "check" {
			return 1
		}
		return 0
	}
	_, errOut, code := run(t, dir, "push", "--yes")
	if code != 1 || mustGet(t, mem.Mem, "/www/index.php") != "v1" {
		t.Fatalf("before_switch failure: code %d\n%s", code, errOut)
	}
	for _, p := range mem.Paths() {
		if meta.IsReserved(strings.TrimPrefix(p, "/www/")) && !strings.HasPrefix(p, "/www/.hoist/") {
			t.Errorf("temp file left: %s", p)
		}
	}
	sh.Task = nil
	if _, errOut, code := run(t, dir, "push", "--yes"); code != 0 || mustGet(t, mem.Mem, "/www/index.php") != "v2" {
		t.Fatalf("code %d\n%s", code, errOut)
	}
	if got := strings.Join(sh.TaskCommands(), "|"); got != "check|check|warm" {
		t.Errorf("tasks %q", got)
	}
	if c := sh.Tasks[len(sh.Tasks)-1]; c.Dir != "/www" || c.Env["HOIST_RELEASE_ID"] != "" {
		t.Errorf("task %+v", c)
	}
	// after_switch fails: the files stay live, exit 4.
	commitChange(t, dir, "index.php", "v3")
	sh.Task = func(cmd, _ string, _ map[string]string, _ io.Writer) int {
		if cmd == "warm" {
			return 2
		}
		return 0
	}
	out, errOut, code := run(t, dir, "push", "--yes")
	if code != 4 || mustGet(t, mem.Mem, "/www/index.php") != "v3" || !strings.Contains(out, "The files are live, but warm failed") {
		t.Errorf("after_switch failure: code %d\n%s\n%s", code, out, errOut)
	}
}
