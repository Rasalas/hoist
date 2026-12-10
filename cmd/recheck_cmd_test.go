package cmd

import (
	"context"
	"strings"
	"testing"
	"time"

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

// inspectionMinute writes old.php again 20 seconds before the inspection:
// its listing shows the inspection's minute, MDTM the earlier second.
func inspectionMinute(mem *remotetest.Mem) {
	mem.Put("/www/old.php", "x")
	mem.Age(20 * time.Second)
}

// On a server whose listings show minutes but MDTM shows seconds, the
// re-check downloads nothing written before the inspection, and still
// notices a write after it that keeps size and listed time.
func TestRecheckUsesExactTimesFromMDTM(t *testing.T) {
	t.Parallel()
	for _, exact := range []bool{false, true} {
		dir := project(t, "staging")
		mem := remotetest.NewMem(atBase())
		mem.Age(time.Hour)
		var c remote.Client = mem
		if exact {
			c = remotetest.Exact{Mem: mem}
		}
		staged, swapped, late := false, false, 0
		fakeServerClient(t, &remotetest.Faults{Client: c,
			OnUpload: func(p string) error {
				if strings.Contains(p, "lock.json") {
					inspectionMinute(mem)
				}
				staged = staged || strings.Contains(p, "index.php.hoist-")
				return nil
			},
			OnRename: func(from, _ string) error {
				swapped = swapped || strings.Contains(from, "index.php.hoist-")
				return nil
			},
			OnDownload: func(string) error {
				if staged && !swapped {
					late++
				}
				return nil
			}})
		if _, errOut, code := run(t, dir, "push", "--yes", "--delete"); code != 0 {
			t.Fatal(errOut)
		}
		if exact && late != 0 || !exact && late == 0 {
			t.Errorf("exact %v: %d downloads after phase 1", exact, late)
		}
	}

	dir := project(t, "staging")
	mem := remotetest.NewMem(atBase())
	mem.Age(time.Hour)
	fakeServerClient(t, &remotetest.Faults{Client: remotetest.Exact{Mem: mem}, OnUpload: func(p string) error {
		if strings.Contains(p, "lock.json") {
			inspectionMinute(mem)
		}
		if strings.Contains(p, "index.php.hoist-") {
			mem.Rewrite("/www/old.php", "y") // same size, same listed minute
		}
		return nil
	}})
	out, errOut, code := run(t, dir, "push", "--yes", "--delete")
	if code != exitDrift || !strings.Contains(out+errOut, "old.php") {
		t.Fatalf("code %d\n%s\n%s", code, out, errOut)
	}
}
