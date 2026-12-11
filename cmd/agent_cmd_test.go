package cmd

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"

	"github.com/rasalas/hoist/internal/agent"
	"github.com/rasalas/hoist/internal/agent/agenttest"
	"github.com/rasalas/hoist/internal/remote/remotetest"
)

// agentProject is an FTPS target with url and tasks that run through the
// PHP agent (ADR 052); the agent emulator answers below /www/public.
func agentProject(t *testing.T, env, extra string) (string, *remotetest.Mem, *agenttest.Server) {
	t.Helper()
	dir := project(t, env)
	files := atBase()
	files["/www/public/index.php"] = "<?php require '../index.php';"
	mem := fakeServer(t, files)
	srv, ag := phpServer(t, mem, "/www/public", "/www", nil)
	cfg := "[targets.web]\nprotocol = \"ftps\"\nhost = \"deploy.example.invalid\"\nuser = \"u\"\nremote_root = \"/www\"\n" +
		"password = \"env:HOIST_TEST_NEVER_SET\"\npublic_dir = \"public\"\nurl = \"" + srv.URL + "/\"\n"
	if env != "" {
		cfg += "env = \"" + env + "\"\n"
	}
	write(t, dir, ".hoist/config.toml", cfg+extra)
	return dir, mem, ag
}

const agentTasks = "[targets.web.tasks]\nafter_switch = [\"laravel:migrate\", \"warm\", \"opcache:reset\"]\n[tasks.warm]\nphp = \"deploy/warm.php\"\n" +
	"[tasks.seed]\nartisan = \"db:seed --class='CouponSeeder'\"\ndestructive = true\n[tasks.shell]\nrun = \"make cache\"\n"

func noAgentLeft(t *testing.T, mem *remotetest.Mem) {
	t.Helper()
	for _, p := range mem.Paths() {
		if strings.Contains(p, "hoist-agent-") || strings.Contains(p, ".hoist-") && strings.HasSuffix(p, ".tmp") {
			t.Errorf("left on the server: %s", p)
		}
	}
}

func TestPushRunsTasksThroughThePHPAgent(t *testing.T) {
	t.Parallel()
	dir, mem, ag := agentProject(t, "staging", agentTasks)
	var ran []string
	var commit string
	ag.Task = func(a agent.Action, env map[string]string, out io.Writer) (int, error) {
		ran = append(ran, a.Kind+" "+strings.Join(a.Argv, " ")+a.File)
		commit = env["HOIST_COMMIT"]
		fmt.Fprintf(out, "did %s\n", a.Name)
		return 0, nil
	}
	out, errOut, code := run(t, dir, "push", "--yes")
	if code != 0 {
		t.Fatalf("code %d\n%s\n%s", code, out, errOut)
	}
	if strings.Join(ran, ",") != "artisan migrate --force,php deploy/warm.php" || len(commit) != 40 {
		t.Errorf("ran %q with commit %q", ran, commit)
	}
	for _, want := range []string{"runs a temporary PHP script on the server", "After  laravel:migrate", "/www/public/hoist-agent-", "did laravel:migrate", "did warm", "OPcache reset through"} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
	if got := strings.Join(ag.Requests, ","); got != "probe,task,task,task,shutdown" {
		t.Errorf("requests %s", got)
	}
	if mustGet(t, mem, "/www/index.php") != "v2" {
		t.Error("index.php not deployed")
	}
	noAgentLeft(t, mem)
}

func TestAFailingAgentTaskLeavesTheFilesLive(t *testing.T) {
	t.Parallel()
	dir, mem, ag := agentProject(t, "staging", agentTasks)
	ag.Task = func(a agent.Action, _ map[string]string, out io.Writer) (int, error) {
		if a.Kind == agent.KindArtisan {
			fmt.Fprintln(out, "SQLSTATE[HY000] [2002] Connection refused")
			return 1, errors.New("Illuminate\\Database\\QueryException")
		}
		return 0, nil
	}
	out, errOut, code := run(t, dir, "push", "--yes", "--json")
	if code != exitInconsistent {
		t.Fatalf("code %d\n%s\n%s", code, out, errOut)
	}
	var doc struct {
		Result string
		Tasks  []struct{ Name, Status, Error string }
	}
	if err := json.Unmarshal([]byte(out), &doc); err != nil {
		t.Fatal(err, out)
	}
	if doc.Result != "task-failed" || len(doc.Tasks) != 3 || doc.Tasks[0].Status != "failed" || !strings.Contains(doc.Tasks[0].Error, "QueryException") || doc.Tasks[1].Status != "skipped" {
		t.Errorf("%+v", doc)
	}
	if mustGet(t, mem, "/www/index.php") != "v2" {
		t.Error("the files should stay live")
	}
	noAgentLeft(t, mem)
}

func TestAnAgentThatDoesNotRunLeavesTheServerUnchanged(t *testing.T) {
	t.Parallel()
	dir, mem, ag := agentProject(t, "staging", agentTasks)
	ag.Text = true // PHP source served as text: a wrong url or public_dir
	out, errOut, code := run(t, dir, "push", "--yes")
	if code != exitFailure || !strings.Contains(out+errOut, "PHP source") || !strings.Contains(out+errOut, "public_dir") {
		t.Fatalf("code %d\n%s\n%s", code, out, errOut)
	}
	if mustGet(t, mem, "/www/index.php") != "v1" {
		t.Error("the server should be unchanged")
	}
	if _, ok := mem.Get("/www/.hoist/deployed.json"); ok {
		t.Error("no marker should be written")
	}
	noAgentLeft(t, mem)
}

func TestNothingIsUploadedBeforeTheConfirmation(t *testing.T) {
	t.Parallel()
	dir, mem, ag := agentProject(t, "", agentTasks)
	out, errOut, code := run(t, dir, "push", "--plan")
	if code != 0 || !strings.Contains(out, "temporary PHP script") {
		t.Fatalf("code %d\n%s\n%s", code, out, errOut)
	}
	out, errOut, code = run(t, dir, "task", "run", "laravel:migrate", "--plan")
	if code != 0 || !strings.Contains(out, "artisan migrate --force") || !strings.Contains(out, "temporary PHP script") {
		t.Fatalf("code %d\n%s\n%s", code, out, errOut)
	}
	// LIVE without a terminal: refused before anything is written.
	if _, _, code := run(t, dir, "task", "run", "laravel:migrate", "--yes"); code != exitUsage {
		t.Errorf("code %d", code)
	}
	if len(ag.Requests) != 0 {
		t.Errorf("requests %v", ag.Requests)
	}
	noAgentLeft(t, mem)
}

func TestTaskRunThroughThePHPAgent(t *testing.T) {
	t.Parallel()
	dir, mem, ag := agentProject(t, "staging", agentTasks)
	ag.Task = func(a agent.Action, env map[string]string, out io.Writer) (int, error) {
		fmt.Fprintf(out, "seeded %s %s\n", strings.Join(a.Argv, " "), env["HOIST_TARGET"])
		return 0, nil
	}
	out, errOut, code := run(t, dir, "task", "run", "seed", "--yes")
	if code != 0 || !strings.Contains(out, "seeded db:seed --class=CouponSeeder web") || !strings.Contains(out, "may change the database") {
		t.Fatalf("code %d\n%s\n%s", code, out, errOut)
	}
	for name, want := range map[string]string{"shell": "has no shell", "composer:install": "deploy vendor/ with include"} {
		if _, errOut, code := run(t, dir, "task", "run", name, "--yes"); code != exitUsage || !strings.Contains(errOut, want) {
			t.Errorf("%s: code %d %s", name, code, errOut)
		}
	}
	ag.Text = true
	out, errOut, code = run(t, dir, "task", "run", "seed", "--yes")
	if code != exitFailure || !strings.Contains(out+errOut, "seed did not run") || !strings.Contains(out+errOut, "nothing changed") {
		t.Errorf("not running: code %d\n%s\n%s", code, out, errOut)
	}
	noAgentLeft(t, mem)
}

func TestABrokenOffAgentRequestEndsWithTheStatusFile(t *testing.T) {
	t.Parallel()
	dir, mem, ag := agentProject(t, "staging", agentTasks)
	ag.BreakOff = true
	ag.Task = func(a agent.Action, _ map[string]string, out io.Writer) (int, error) {
		fmt.Fprintf(out, "Migrated: 2026_12_01_000000_create_coupons_table\n")
		return 0, nil
	}
	out, errOut, code := run(t, dir, "task", "run", "laravel:migrate", "--yes")
	if code != 0 || !strings.Contains(out, "502 Bad Gateway") || !strings.Contains(out, "status file") || !strings.Contains(out, "create_coupons_table") {
		t.Fatalf("code %d\n%s\n%s", code, out, errOut)
	}
	ag.Task = func(agent.Action, map[string]string, io.Writer) (int, error) {
		return 2, errors.New("migration failed")
	}
	if out, errOut, code := run(t, dir, "task", "run", "laravel:migrate", "--yes"); code != exitInconsistent || !strings.Contains(out+errOut, "migration failed") {
		t.Errorf("code %d\n%s\n%s", code, out, errOut)
	}
	noAgentLeft(t, mem)
}

func TestALeftoverAgentIsExposedUntilCleaned(t *testing.T) {
	t.Parallel()
	dir, mem, _ := agentProject(t, "staging", agentTasks)
	id := "0123456789abcdef0123456789abcdef"
	mem.Put("/www/public/hoist-agent-"+id+".php", "<?php")
	mem.Put("/www/.hoist/hoist-agent-"+id+".key", "k")
	mem.Put("/www/.hoist/hoist-agent-"+id+".status", "{}")
	out, errOut, code := run(t, dir, "doctor")
	if code != exitDrift || !strings.Contains(out, "hoist-agent-"+id+".php") || !strings.Contains(out, "hoist clean removes it") {
		t.Fatalf("doctor: code %d\n%s\n%s", code, out, errOut)
	}
	out, errOut, code = run(t, dir, "clean", "--yes")
	if code != 0 || !strings.Contains(out, "Removed 3 leftover files") {
		t.Fatalf("clean: code %d\n%s\n%s", code, out, errOut)
	}
	noAgentLeft(t, mem)
}

func TestUnlockNamesTheLeftoverAgent(t *testing.T) {
	t.Parallel()
	dir, mem, _ := agentProject(t, "staging", agentTasks)
	mem.Put("/www/.hoist/lock.json", `{"schema":1,"token":"0a1b2c3d4e5f6071","operation":"push","acquired_at":"2026-12-10T09:00:00Z","expires_at":"2026-12-10T09:05:00Z"}`)
	mem.Put("/www/public/hoist-agent-0123456789abcdef0123456789abcdef.php", "<?php")
	out, errOut, code := run(t, dir, "unlock", "--yes")
	if code != 0 || !strings.Contains(out, "left 1 file") || !strings.Contains(out, "hoist-agent-0123456789abcdef0123456789abcdef.php") {
		t.Fatalf("code %d\n%s\n%s", code, out, errOut)
	}
}
