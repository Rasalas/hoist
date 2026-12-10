package cmd

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/rasalas/hoist/internal/app"
	"github.com/rasalas/hoist/internal/config"
	"github.com/rasalas/hoist/internal/deploy"
	"github.com/rasalas/hoist/internal/remote/remotetest"
	"github.com/rasalas/hoist/internal/ui/presenter"
)

// planned saves a plan with push --plan --json and returns its id.
func savePlan(t *testing.T, dir string, args ...string) string {
	t.Helper()
	out, errOut, code := run(t, dir, append([]string{"push", "--plan", "--json"}, args...)...)
	if code != 0 {
		t.Fatalf("--plan: code %d\n%s\n%s", code, out, errOut)
	}
	var doc struct {
		Result string `json:"result"`
		Plan   struct {
			ID   string `json:"id"`
			Path string `json:"path"`
		} `json:"plan"`
	}
	if err := json.Unmarshal([]byte(out), &doc); err != nil || doc.Result != "planned" || doc.Plan.ID == "" {
		t.Fatalf("--plan json %+v %v\n%s", doc, err, out)
	}
	fi, err := os.Stat(filepath.Join(dir, filepath.FromSlash(doc.Plan.Path)))
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("plan file %v %v", fi, err)
	}
	if di, _ := os.Stat(filepath.Join(dir, config.PlansDir)); di.Mode().Perm() != 0o700 {
		t.Errorf("plans folder mode %v", di.Mode().Perm())
	}
	return doc.Plan.ID
}

func TestPlanThenApplyOnALiveTarget(t *testing.T) {
	t.Parallel()
	dir := project(t, "")
	mem := fakeServer(t, atBase())
	id := savePlan(t, dir, "--delete")
	if got := mustGet(t, mem, "/www/index.php"); got != "v1" {
		t.Fatalf("--plan changed the server: %q", got)
	}
	if bs, _ := filepath.Glob(filepath.Join(dir, ".hoist", "backups", "2*")); len(bs) > 0 {
		t.Errorf("--plan left backup folders %v", bs)
	}
	out, errOut, code := run(t, dir, "push", "--apply", id, "--json")
	if code != 0 {
		t.Fatalf("--apply: code %d\n%s\n%s", code, out, errOut)
	}
	if !strings.Contains(out, `"plan_id": "`+id+`"`) {
		t.Errorf("json lacks plan_id:\n%s", out)
	}
	if got := mustGet(t, mem, "/www/index.php"); got != "v2" {
		t.Errorf("index.php = %q", got)
	}
	if _, ok := mem.Get("/www/old.php"); ok {
		t.Error("the armed delete did not run")
	}
	if _, err := os.Stat(filepath.Join(dir, config.PlansDir, id+".json")); !os.IsNotExist(err) {
		t.Errorf("applied plan not removed: %v", err)
	}
	if _, _, code := run(t, dir, "push", "--apply", id); code != exitUsage {
		t.Errorf("second --apply: code %d", code)
	}
}

func TestApplyRefusesWhatChanged(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		change func(t *testing.T, dir string, mem *remotetest.Mem)
		code   int
		want   string
	}{
		{"local content", func(t *testing.T, dir string, _ *remotetest.Mem) { write(t, dir, "index.php", "v3") }, exitUsage, "local content changed"},
		{"HEAD moved", func(t *testing.T, dir string, _ *remotetest.Mem) {
			write(t, dir, "new.php", "n")
			git(t, dir, "add", "new.php")
			git(t, dir, "commit", "-qm", "more")
		}, exitUsage, "HEAD moved"},
		{"server file", func(t *testing.T, _ string, mem *remotetest.Mem) { mem.Files["/www/index.php"] = []byte("hotfix") }, exitDrift, "server changed"},
		{"marker", func(t *testing.T, _ string, mem *remotetest.Mem) {
			mem.Dirs["/www/.hoist"] = true
			mem.Files["/www/.hoist/deployed.json"] = []byte(`{"schema":1,"commit":"0000000000000000000000000000000000000000"}`)
		}, exitDrift, "server changed"},
		{"target", func(t *testing.T, dir string, _ *remotetest.Mem) {
			cfg, _ := os.ReadFile(filepath.Join(dir, ".hoist", "config.toml"))
			write(t, dir, ".hoist/config.toml", strings.Replace(string(cfg), `"/www"`, `"/www2"`, 1))
		}, exitUsage, "was made for target"},
		{"expired", func(t *testing.T, _ string, _ *remotetest.Mem) {
			testRuntime(t).Now = func() time.Time { return time.Now().Add(app.PlanTTL + time.Minute) }
		}, exitUsage, "expired"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			dir := project(t, "")
			mem := fakeServer(t, atBase())
			id := savePlan(t, dir)
			c.change(t, dir, mem)
			out, errOut, code := run(t, dir, "push", "--apply", id)
			if code != c.code || !strings.Contains(out+errOut, c.want) {
				t.Errorf("code %d, want %d with %q\n%s\n%s", code, c.code, c.want, out, errOut)
			}
			if c.name != "server file" && c.name != "local content" {
				if got := string(mem.Files["/www/index.php"]); got == "v2" {
					t.Error("a refused plan uploaded anyway")
				}
			}
		})
	}
}

func TestApplyRejectsOtherFlagsAndUnknownIDs(t *testing.T) {
	t.Parallel()
	dir := project(t, "")
	fakeServer(t, atBase())
	id := savePlan(t, dir)
	for _, args := range [][]string{
		{"push", "--apply", id, "--delete"},
		{"push", "--apply", id, "--force"},
		{"push", "--apply", id, "index.php"},
		{"push", "--apply", "12345678"},
		{"push", "--apply", "not-an-id"},
		{"rollback", "--apply", id},
	} {
		if _, errOut, code := run(t, dir, args...); code != exitUsage {
			t.Errorf("%v: code %d\n%s", args, code, errOut)
		}
	}
}

func TestPlanWithDriftSavesNothing(t *testing.T) {
	t.Parallel()
	dir := project(t, "")
	fakeServer(t, map[string]string{"/www/index.php": "hotfix", "/www/old.php": "x"})
	_, _, code := run(t, dir, "push", "--plan")
	if code != exitDrift {
		t.Fatalf("code %d", code)
	}
	if ps, _ := filepath.Glob(filepath.Join(dir, config.PlansDir, "*.json")); len(ps) > 0 {
		t.Errorf("plan saved despite drift: %v", ps)
	}
}

func TestRollbackPlanAndApply(t *testing.T) {
	t.Parallel()
	dir := project(t, "")
	mem := fakeServer(t, atBase())
	if _, errOut, code := run(t, dir, "push", "--apply", savePlan(t, dir)); code != 0 {
		t.Fatalf("push: %d %s", code, errOut)
	}
	out, errOut, code := run(t, dir, "rollback", "--plan", "--json")
	if code != 0 {
		t.Fatalf("rollback --plan: %d\n%s\n%s", code, out, errOut)
	}
	var doc struct {
		Plan struct{ ID string } `json:"plan"`
	}
	_ = json.Unmarshal([]byte(out), &doc)
	if _, errOut, code := run(t, dir, "rollback", "--apply", doc.Plan.ID); code != 0 {
		t.Fatalf("rollback --apply: %d %s", code, errOut)
	}
	if got := mustGet(t, mem, "/www/index.php"); got != "v1" {
		t.Errorf("index.php = %q after rollback", got)
	}
}

func TestCreatedFolderIsRemovedByRollbackWhileEmpty(t *testing.T) {
	t.Parallel()
	for _, keep := range []bool{false, true} {
		dir := project(t, "staging")
		mem := fakeServer(t, atBase())
		s := &app.Session{Project: &config.Project{Root: dir}, Target: &config.Target{Name: "web", RemoteRoot: "/www"}}
		id, err := testApp(t).CreateFolder(context.Background(), s, mem, "/www/new/sub")
		if err != nil {
			t.Fatal(err)
		}
		if !mem.Dirs["/www/new/sub"] {
			t.Fatalf("folder not created: %v", mem.Paths())
		}
		m, err := deploy.Backups{Dir: filepath.Join(dir, ".hoist", "backups")}.Load(id)
		if err != nil || m.Kind != deploy.KindMkdir || len(m.CreatedDirs) != 2 {
			t.Fatalf("manifest %+v %v", m, err)
		}
		if keep {
			mem.Files["/www/new/sub/x.txt"] = []byte("x")
		}
		out, errOut, code := run(t, dir, "rollback", "--yes")
		if code != 0 {
			t.Fatalf("rollback: %d\n%s\n%s", code, out, errOut)
		}
		if mem.Dirs["/www/new"] == keep {
			continue
		}
		t.Errorf("keep=%v: folder state %v\n%s", keep, mem.Dirs, out)
	}
}

func TestRollingBackTheRemoteRootFolderWarns(t *testing.T) {
	t.Parallel()
	dir := project(t, "staging")
	mem := fakeServer(t, map[string]string{})
	s := &app.Session{Project: &config.Project{Root: dir}, Target: &config.Target{Name: "web", RemoteRoot: "/www"}}
	if _, err := testApp(t).CreateFolder(context.Background(), s, mem, "/www"); err != nil {
		t.Fatal(err)
	}
	out, errOut, code := run(t, dir, "rollback", "--yes")
	if code != 0 || !strings.Contains(out, "remote_root of web is /www") {
		t.Fatalf("rollback: %d\n%s\n%s", code, out, errOut)
	}
}

// testApp is an App on the test's runtime with plain output.
func testApp(t *testing.T) *app.App {
	rt := *testRuntime(t)
	var out, errb bytes.Buffer
	rt.Stdout, rt.Stderr = &out, &errb
	o, ix := presenter.New(&rt, presenter.Options{})
	return &app.App{RT: &rt, Out: o, Ask: ix}
}
