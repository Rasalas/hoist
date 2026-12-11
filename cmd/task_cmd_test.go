package cmd

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/rasalas/hoist/internal/agent/agenttest"
	"github.com/rasalas/hoist/internal/remote"
	"github.com/rasalas/hoist/internal/remote/remotetest"
)

const taskConfig = "[tasks.warm]\nrun = \"php warm.php\"\n[tasks.wipe]\nrun = \"php wipe.php\"\ndestructive = true\n"

func TestTaskRunInTheLiveRelease(t *testing.T) {
	t.Parallel()
	dir, _, sh, id := liveReleaseProject(t, taskConfig, nil)
	sh.Task = func(cmd, dir string, env map[string]string, out io.Writer) int {
		fmt.Fprintln(out, "warmed")
		return 0
	}
	out, errOut, code := run(t, dir, "task", "run", "warm", "--yes")
	if code != 0 || !strings.Contains(out, "Ran warm") {
		t.Fatalf("code %d\n%s\n%s", code, out, errOut)
	}
	call := sh.Tasks[len(sh.Tasks)-1]
	if call.Command != "php warm.php" || call.Dir != "/www/releases/"+id || call.Env["HOIST_RELEASE_ID"] != id || call.Env["HOIST_TARGET"] != "web" {
		t.Errorf("task call %+v", call)
	}
	logs, _ := filepath.Glob(filepath.Join(dir, ".hoist/logs/*/tasks/run.log"))
	if len(logs) != 1 {
		t.Fatalf("logs %v", logs)
	}
	if b, _ := os.ReadFile(logs[0]); !strings.Contains(string(b), "warmed") {
		t.Errorf("log %q", b)
	}
}

func TestTaskRunFailureExits4(t *testing.T) {
	t.Parallel()
	dir, _, sh, _ := liveReleaseProject(t, taskConfig, nil)
	sh.Task = func(cmd, dir string, env map[string]string, out io.Writer) int {
		fmt.Fprintln(out, "boom")
		return 3
	}
	out, errOut, code := run(t, dir, "task", "run", "warm", "--yes", "--json")
	if code != 4 {
		t.Fatalf("code %d\n%s\n%s", code, out, errOut)
	}
	var doc struct {
		Result string
		Tasks  []struct{ Name, Status string }
	}
	if err := json.Unmarshal([]byte(out), &doc); err != nil {
		t.Fatal(err, out)
	}
	if doc.Result != "task-failed" || len(doc.Tasks) != 1 || doc.Tasks[0].Status != "failed" {
		t.Errorf("%+v\n%s", doc, out)
	}
}

func TestTaskRunDestructiveNeedsConfirmation(t *testing.T) {
	t.Parallel()
	dir := project(t, "live")
	write(t, dir, ".hoist/config.toml", "[targets.web]\nprotocol = \"ssh\"\nhost = \"deploy.example.invalid\"\nremote_root = \"/www\"\nstrategy = \"filephase\"\n"+taskConfig)
	mem := remotetest.NewShellMem(atBase())
	sh := remotetest.NewShell(mem)
	rt := testRuntime(t)
	rt.Dial = func(context.Context, remote.Options) (remote.Client, error) { return mem, nil }
	// Without a terminal LIVE refuses, --yes included.
	_, errOut, code := run(t, dir, "task", "run", "wipe", "--yes")
	if code != exitUsage || !strings.Contains(errOut, "--plan") || len(sh.Tasks) != 0 {
		t.Fatalf("code %d: %s", code, errOut)
	}
	var asked []string
	rt.StdinTTY, rt.StdoutTTY = true, true
	rt.Line = func(q string) (string, error) { asked = append(asked, q); return "no", nil }
	rt.YesNo = func(q string, def bool) (bool, error) { asked = append(asked, q); return false, nil }
	_, _, code = run(t, dir, "--plain", "task", "run", "wipe")
	if code != exitAbort || len(sh.Tasks) != 0 {
		t.Fatalf("code %d, tasks %v", code, sh.Tasks)
	}
	if len(asked) == 0 || !strings.Contains(strings.Join(asked, "\n"), "may change the database") {
		t.Errorf("asked %q", asked)
	}
	// filephase targets run in remote_root.
	rt.Line = func(q string) (string, error) { return "web", nil }
	rt.YesNo = func(q string, def bool) (bool, error) { return true, nil }
	out, errOut, code := run(t, dir, "--plain", "task", "run", "wipe")
	if code != 0 || len(sh.Tasks) != 1 || sh.Tasks[0].Dir != "/www" {
		t.Fatalf("code %d %v\n%s\n%s", code, sh.Tasks, out, errOut)
	}
}

func TestTaskRunPlanAndApply(t *testing.T) {
	t.Parallel()
	dir, mem, sh, _ := liveReleaseProject(t, taskConfig, nil)
	out, errOut, code := run(t, dir, "task", "run", "warm", "--plan")
	id := regexp.MustCompile(`--apply ([0-9a-f]{8})`).FindStringSubmatch(out)
	if code != 0 || id == nil || len(sh.Tasks) != 0 {
		t.Fatalf("code %d\n%s\n%s", code, out, errOut)
	}
	out, errOut, code = run(t, dir, "task", "run", "--apply", id[1])
	if code != 0 || len(sh.Tasks) != 1 || sh.Tasks[0].Command != "php warm.php" {
		t.Fatalf("code %d %v\n%s\n%s", code, sh.Tasks, out, errOut)
	}
	// A new release since the plan: the plan drifted.
	out, _, _ = run(t, dir, "task", "run", "warm", "--plan")
	id = regexp.MustCompile(`--apply ([0-9a-f]{8})`).FindStringSubmatch(out)
	commitChange(t, dir, "index.php", "v3")
	if _, errOut, code := run(t, dir, "push", "--yes"); code != 0 {
		t.Fatal(errOut)
	}
	_ = mem
	if _, errOut, code := run(t, dir, "task", "run", "--apply", id[1]); code != exitDrift || len(sh.Tasks) != 1 {
		t.Errorf("code %d %v: %s", code, sh.Tasks, errOut)
	}
}

func TestTaskRunRefusals(t *testing.T) {
	t.Parallel()
	dir := project(t, "staging")
	write(t, dir, ".hoist/config.toml", "[targets.web]\nenv = \"staging\"\nprotocol = \"sftp\"\nuser = \"u\"\nhost = \"deploy.example.invalid\"\nremote_root = \"/www\"\n"+taskConfig)
	if _, errOut, code := run(t, dir, "task", "run", "warm", "--yes"); code != exitUsage || !strings.Contains(errOut, "has no shell") {
		t.Errorf("sftp: %d %s", code, errOut)
	}
	dir = sshProject(t, taskConfig+"[tasks.fmt]\nrun = \"x\"\nwhere = \"local\"\n")
	for task, want := range map[string]string{"nope": "neither a built-in", "fmt": "on this machine"} {
		if _, errOut, code := run(t, dir, "task", "run", task, "--yes"); code != exitUsage || !strings.Contains(errOut, want) {
			t.Errorf("%s: %d %s", task, code, errOut)
		}
	}
}

// phpServer answers the PHP agent below web like PHP would (ADR 052);
// fail turns every answer into a 500.
func phpServer(t *testing.T, c remote.Client, web, metaRoot string, fail *bool) (*httptest.Server, *agenttest.Server) {
	ag := &agenttest.Server{C: c, WebRoot: web, MetaRoot: metaRoot}
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if fail != nil && *fail {
			http.Error(w, "boom", http.StatusInternalServerError)
			return
		}
		ag.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	testRuntime(t).HTTP = srv.Client()
	return srv, ag
}

func count(ss []string, s string) int {
	n := 0
	for _, x := range ss {
		if x == s {
			n++
		}
	}
	return n
}

func TestOpcacheResetThroughURL(t *testing.T) {
	t.Parallel()
	dir, mem, _, _ := liveReleaseProject(t, "", nil)
	fail := false
	srv, ag := phpServer(t, mem, "/www/current", "/www", &fail)
	write(t, dir, ".hoist/config.toml", strings.Replace(readFile(t, dir, ".hoist/config.toml"), "[targets.web]\n", "[targets.web]\nurl = \""+srv.URL+"/\"\n", 1)+"[targets.web.tasks]\nafter_switch = [\"opcache:reset\"]\n")
	commitChange(t, dir, "index.php", "v3")
	out, errOut, code := run(t, dir, "push", "--yes")
	if code != 0 || count(ag.Requests, "task") != 1 || !strings.Contains(out, "OPcache reset through") || !strings.Contains(out, "temporary PHP script") {
		t.Fatalf("code %d %v\n%s\n%s", code, ag.Requests, out, errOut)
	}
	out, errOut, code = run(t, dir, "task", "run", "opcache:reset", "--yes")
	if code != 0 || count(ag.Requests, "task") != 2 || count(ag.Requests, "shutdown") != 2 {
		t.Fatalf("code %d %v\n%s\n%s", code, ag.Requests, out, errOut)
	}
	ag.Opcache = "denied"
	if out, errOut, code := run(t, dir, "task", "run", "opcache:reset", "--yes"); code != exitInconsistent || !strings.Contains(out+errOut, "opcache_reset() was refused") {
		t.Errorf("refused: code %d\n%s\n%s", code, out, errOut)
	}
	ag.Opcache = "off"
	if out, errOut, code := run(t, dir, "task", "run", "opcache:reset", "--yes"); code != 0 || !strings.Contains(out, "OPcache is not enabled") {
		t.Errorf("off: code %d\n%s\n%s", code, out, errOut)
	}
	fail = true
	if out, errOut, code := run(t, dir, "task", "run", "opcache:reset", "--yes"); code != exitInconsistent || !strings.Contains(out+errOut, "500 Internal Server Error") {
		t.Errorf("failing script: code %d\n%s\n%s", code, out, errOut)
	}
	for _, p := range mem.Paths() {
		if strings.Contains(p, "hoist-agent-") || strings.Contains(p, "hoist-opcache-") {
			t.Errorf("left on the server: %s", p)
		}
	}
}
