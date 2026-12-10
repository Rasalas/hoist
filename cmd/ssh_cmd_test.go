package cmd

import (
	"context"
	"strings"
	"testing"

	"github.com/rasalas/hoist/internal/remote"
	"github.com/rasalas/hoist/internal/remote/remotetest"
)

// sshProject is project() with an ssh target; extra is appended to [targets.web].
func sshProject(t *testing.T, extra string) string {
	t.Helper()
	dir := project(t, "staging")
	write(t, dir, ".hoist/config.toml", "[targets.web]\nenv = \"staging\"\nprotocol = \"ssh\"\nhost = \"deploy.example.invalid\"\nremote_root = \"/www\"\n"+extra)
	return dir
}

func TestReleaseTargetsAreNotImplementedYet(t *testing.T) {
	t.Parallel()
	for name, extra := range map[string]string{"auto": "", "releases": "strategy = \"releases\"\n"} {
		dir := sshProject(t, extra)
		dialed := false
		testRuntime(t).Dial = func(context.Context, remote.Options) (remote.Client, error) { dialed = true; return nil, nil }
		for _, args := range [][]string{{"push", "--yes"}, {"status"}} {
			_, errOut, code := run(t, dir, args...)
			if code != 2 || !strings.Contains(errOut, "not implement yet") || dialed {
				t.Errorf("%s %v: code %d dialed %v\n%s", name, args, code, dialed, errOut)
			}
		}
	}
}

func TestTasksAreNotImplementedYet(t *testing.T) {
	t.Parallel()
	dir := sshProject(t, "strategy = \"filephase\"\n[targets.web.tasks]\nafter_switch = [\"laravel:optimize\"]\n")
	_, errOut, code := run(t, dir, "push", "--yes")
	if code != 2 || !strings.Contains(errOut, "runs tasks") {
		t.Errorf("code %d\n%s", code, errOut)
	}
}

func TestFilePhaseOverSSH(t *testing.T) {
	t.Parallel()
	dir := sshProject(t, "strategy = \"filephase\"\n")
	mem := remotetest.NewShellMem(atBase())
	var got remote.Options
	testRuntime(t).Dial = func(_ context.Context, o remote.Options) (remote.Client, error) { got = o; return mem, nil }
	out, errOut, code := run(t, dir, "push", "--yes", "--delete")
	if code != 0 {
		t.Fatalf("code %d\n%s\n%s", code, out, errOut)
	}
	if mustGet(t, mem.Mem, "/www/index.php") != "v2" {
		t.Error("index.php not uploaded")
	}
	if e := got.Endpoint; e.Protocol != remote.SSH || e.Port != 0 || e.User != "" || got.Getenv == nil || got.SSHConfig != "" {
		t.Errorf("dial options %+v", got)
	}
}
