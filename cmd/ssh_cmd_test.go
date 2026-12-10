package cmd

import (
	"context"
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
