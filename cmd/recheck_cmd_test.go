package cmd

import (
	"context"
	"strings"
	"testing"

	"github.com/rasalas/hoist/internal/remote"
	"github.com/rasalas/hoist/internal/remote/remotetest"
)

// changeDuringUpload edits old.php on the server while phase 1 uploads index.php.
func changeDuringUpload(t *testing.T, mem *remotetest.Mem) {
	t.Helper()
	fakeServerClient(t, &remotetest.Faults{Client: mem, OnUpload: func(p string) error {
		if strings.Contains(p, "index.php.hoist-") {
			mem.Put("/www/old.php", "edited in FileZilla")
		}
		return nil
	}})
}

func assertStoppedBeforeSwap(t *testing.T, mem *remotetest.Mem, out, errOut string, code int) {
	t.Helper()
	if code != exitDrift || !strings.Contains(out+errOut, "Stopped before the swap") || !strings.Contains(out+errOut, "old.php") {
		t.Fatalf("code %d\n%s\n%s", code, out, errOut)
	}
	if mustGet(t, mem, "/www/index.php") != "v1" || mustGet(t, mem, "/www/old.php") != "edited in FileZilla" {
		t.Error("the server changed")
	}
	for _, p := range mem.Paths() {
		if strings.Contains(p, ".hoist-") || strings.HasSuffix(p, "deployed.json") {
			t.Errorf("left on the server: %s", p)
		}
	}
}

func TestPushStopsWhenTheServerChangesBeforeTheSwap(t *testing.T) {
	t.Parallel()
	dir := project(t, "staging")
	mem := remotetest.NewMem(atBase())
	changeDuringUpload(t, mem)
	out, errOut, code := run(t, dir, "push", "--yes", "--delete")
	assertStoppedBeforeSwap(t, mem, out, errOut, code)
	if !strings.Contains(out, "hoist pull") {
		t.Errorf("no hint at hoist pull:\n%s", out)
	}
	out, _, _ = run(t, dir, "push", "--yes", "--delete", "--json")
	if !strings.Contains(out, `"result": "drift"`) {
		t.Errorf("json %s", out)
	}
}

func TestApplyStopsWhenTheServerChangesBeforeTheSwap(t *testing.T) {
	t.Parallel()
	dir := project(t, "")
	mem := fakeServer(t, atBase())
	id := savePlan(t, dir, "--delete")
	changeDuringUpload(t, mem)
	out, errOut, code := run(t, dir, "push", "--apply", id)
	assertStoppedBeforeSwap(t, mem, out, errOut, code)
}

const otherRelease = "20200101T000000Z-aaaaaaa"

func TestReleasePushStopsWhenTheLiveReleaseChangesBeforeTheSwitch(t *testing.T) {
	t.Parallel()
	for name, change := range map[string]func(t *testing.T, mem *remotetest.ShellMem){
		"hot edit":         func(_ *testing.T, mem *remotetest.ShellMem) { mem.Put("/www/current/index.php", "hotfix") },
		"current switched": func(t *testing.T, mem *remotetest.ShellMem) { pointAt(t, mem, otherRelease) },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir := sshProject(t, "")
			mem, _ := releaseServer(t, nil)
			if _, errOut, code := run(t, dir, "push", "--yes"); code != 0 {
				t.Fatal(errOut)
			}
			first := currentRelease(t, mem)
			// Another release, as another run would have made it.
			_ = mem.MkdirAll(context.Background(), "/www/releases/"+otherRelease)
			commitChange(t, dir, "index.php", "v3")
			prev := mem.Run
			mem.Run = func(ctx context.Context, cmd string, o remote.ExecOptions) (int, error) {
				if strings.Contains(cmd, "tar -xzf") { // staging the new release, after the inspection
					change(t, mem)
				}
				return prev(ctx, cmd, o)
			}
			out, errOut, code := run(t, dir, "push", "--yes")
			if code != exitDrift || !strings.Contains(out+errOut, "Stopped before the swap") {
				t.Fatalf("code %d\n%s\n%s", code, out, errOut)
			}
			if name == "hot edit" && (currentRelease(t, mem) != first || mustGet(t, mem.Mem, "/www/current/index.php") != "hotfix") {
				t.Error("the live release changed")
			}
			rels, _ := mem.List(context.Background(), "/www/releases")
			for _, e := range rels {
				if e.Name != first && e.Name != otherRelease {
					t.Errorf("release folder left: %s", e.Name)
				}
			}
		})
	}
}
