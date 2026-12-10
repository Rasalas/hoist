package deploy

import (
	"context"
	"errors"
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

// releaseTree writes files locally and returns them as upload candidates.
func releaseTree(t *testing.T, files map[string]string) []Item {
	t.Helper()
	dir := t.TempDir()
	var items []Item
	for rel, body := range files {
		p := filepath.Join(dir, filepath.FromSlash(rel))
		os.MkdirAll(filepath.Dir(p), 0o755)
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		items = append(items, Item{Op: Upload, Rel: rel, Local: p, Remote: remote.Join("app/current", rel), Size: int64(len(body))})
	}
	sortItems(items)
	return items
}

func releaseSpec(t *testing.T, id string, items []Item, rp ReleasePlan) Spec {
	rp.ID = id
	if rp.Keep == 0 {
		rp.Keep = 2
	}
	rp.Record.Commit = strings.Repeat("a", 40)
	return Spec{Strategy: Releases{}, Kind: KindDeploy, Target: "app", RemoteRoot: "app", Uploads: items,
		Backups: Backups{Dir: t.TempDir()}, Release: &rp,
		Marker: func(MarkerInput) ([]byte, bool) {
			return (&meta.Marker{Schema: 1, Commit: strings.Repeat("a", 40), Release: id}).Encode(), false
		}}
}

func runRelease(t *testing.T, c remote.Client, spec Spec, force bool) Outcome {
	t.Helper()
	p, err := Prepare(context.Background(), c, spec, func(int, int) {})
	if err != nil {
		t.Fatal(err)
	}
	a, err := Authorize(p, Request{Confirm: ConfirmInteractive, Force: force})
	if err != nil {
		t.Fatal(err)
	}
	return Execute(context.Background(), a, nil)
}

func TestReleasesPushDeltaSharedAndPrune(t *testing.T) {
	mem := remotetest.NewShellMem(map[string]string{"app/shared/.env": "APP_KEY=x"})
	sh := remotetest.NewShell(mem)
	shared := []string{".env", "storage/"}

	out := runRelease(t, mem, releaseSpec(t, "20261210T090000Z-aaaaaaa", releaseTree(t, map[string]string{
		"index.php": "v1", "lib/a.php": "a", "storage/app/.gitignore": "*",
	}), ReleasePlan{Shared: shared}), false)
	if out.State != Complete || out.Release != "20261210T090000Z-aaaaaaa" {
		t.Fatalf("first push: %+v", out)
	}
	if l, _ := mem.Link("app/current"); l != "releases/20261210T090000Z-aaaaaaa" {
		t.Errorf("current -> %q", l)
	}
	if got, _ := mem.Get("app/current/.env"); got != "APP_KEY=x" {
		t.Errorf(".env through the link: %q", got)
	}
	if got, _ := mem.Get("app/shared/storage/app/.gitignore"); got != "*" {
		t.Errorf("storage was not seeded: %q", got)
	}
	if l, _ := mem.Link("app/releases/20261210T090000Z-aaaaaaa/storage"); l != "../../shared/storage" {
		t.Errorf("storage link %q", l)
	}

	// A file written at run time inside the release does not carry over.
	mem.Files["app/releases/20261210T090000Z-aaaaaaa/cache.php"] = []byte("stale")
	p, err := Prepare(context.Background(), mem, releaseSpec(t, "20261210T100000Z-bbbbbbb", releaseTree(t, map[string]string{
		"index.php": "v2", "lib/b.php": "b",
	}), ReleasePlan{Shared: shared}), func(int, int) {})
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Uploads()) != 2 || len(p.Deletes()) != 1 || p.Deletes()[0].Rel != "lib/a.php" || p.Release().Current != "20261210T090000Z-aaaaaaa" {
		t.Fatalf("plan: ups %v dels %v", p.Uploads(), p.Deletes())
	}
	a, _ := Authorize(p, Request{Confirm: ConfirmInteractive})
	out = Execute(context.Background(), a, nil)
	if out.State != Complete {
		t.Fatalf("second push: %+v", out)
	}
	rel := "app/releases/20261210T100000Z-bbbbbbb/"
	for f, want := range map[string]string{"index.php": "v2", "lib/b.php": "b", "lib/a.php": "", "cache.php": ""} {
		if got, _ := mem.Get(rel + f); got != want {
			t.Errorf("%s = %q, want %q", f, got, want)
		}
	}
	if !strings.Contains(strings.Join(mem.Commands, "\n"), "cp -a --reflink=auto app/releases/20261210T090000Z-aaaaaaa app/releases/20261210T100000Z-bbbbbbb.hoist-staging") {
		t.Errorf("no delta copy:\n%s", strings.Join(mem.Commands, "\n"))
	}
	rec, _, err := meta.Store{C: mem, Root: "app"}.ReadRelease(context.Background(), "20261210T090000Z-aaaaaaa")
	if err != nil || rec.State != meta.ReleaseRetired {
		t.Errorf("old record %+v %v", rec, err)
	}

	// A third release prunes the first (keep 2).
	sh.NoReflink = true
	out = runRelease(t, mem, releaseSpec(t, "20261210T110000Z-ccccccc", releaseTree(t, map[string]string{"index.php": "v3"}), ReleasePlan{Shared: shared}), false)
	if out.State != Complete || strings.Join(out.Pruned, ",") != "20261210T090000Z-aaaaaaa" || mem.HasDir("app/releases/20261210T090000Z-aaaaaaa") {
		t.Fatalf("prune: %+v", out)
	}
}

func TestReleasesHotEditsAndTaskFailures(t *testing.T) {
	mem := remotetest.NewShellMem(nil)
	sh := remotetest.NewShell(mem)
	first := "20261210T090000Z-aaaaaaa"
	if out := runRelease(t, mem, releaseSpec(t, first, releaseTree(t, map[string]string{"index.php": "v1", "b.php": "b"}), ReleasePlan{}), false); out.State != Complete {
		t.Fatal(out)
	}
	mem.Files["app/releases/"+first+"/index.php"] = []byte("hot")
	p, err := Prepare(context.Background(), mem, releaseSpec(t, "20261210T100000Z-bbbbbbb", releaseTree(t, map[string]string{"index.php": "v2", "b.php": "b"}), ReleasePlan{}), func(int, int) {})
	if err != nil {
		t.Fatal(err)
	}
	var de *DriftError
	if _, err := Authorize(p, Request{Confirm: ConfirmInteractive}); !errors.As(err, &de) || de.States[0].Item.Rel != "index.php" {
		t.Fatalf("hot edit: %v", err)
	}
	p.Discard()

	// before_switch fails: the new release is removed, current stays.
	tasks := func(fail string) func(ctx context.Context, hook, dir string) []task.Result {
		return func(ctx context.Context, hook, dir string) []task.Result {
			r := task.Result{Name: hook + "-task", Hook: hook, Status: task.Done}
			if hook == fail {
				r.Status = task.Failed
			}
			return []task.Result{r}
		}
	}
	mem.Files["app/releases/"+first+"/index.php"] = []byte("v1")
	out := runRelease(t, mem, releaseSpec(t, "20261210T100000Z-bbbbbbb", releaseTree(t, map[string]string{"index.php": "v2"}), ReleasePlan{Tasks: tasks("before_switch")}), false)
	if out.State != Unchanged || out.Stage != StageBeforeSwitch || mem.HasDir("app/releases/20261210T100000Z-bbbbbbb") {
		t.Fatalf("before_switch failure: %+v", out)
	}
	if l, _ := mem.Link("app/current"); l != "releases/"+first {
		t.Errorf("current moved: %q", l)
	}
	// after_switch fails: the release stays live, nothing is pruned.
	out = runRelease(t, mem, releaseSpec(t, "20261210T110000Z-ccccccc", releaseTree(t, map[string]string{"index.php": "v3"}), ReleasePlan{Tasks: tasks("after_switch")}), false)
	if out.State != TaskFailed || out.Release != "20261210T110000Z-ccccccc" {
		t.Fatalf("after_switch failure: %+v", out)
	}
	_ = sh
}

func TestReleasesRefuseAFolderAtCurrent(t *testing.T) {
	mem := remotetest.NewShellMem(map[string]string{"app/current/index.php": "x"})
	remotetest.NewShell(mem)
	_, err := Prepare(context.Background(), mem, releaseSpec(t, "20261210T090000Z-aaaaaaa", nil, ReleasePlan{}), nil)
	var cd *CurrentDirError
	if !errors.As(err, &cd) {
		t.Fatalf("got %v", err)
	}
}

func TestReleasesStopOnMissingSharedFile(t *testing.T) {
	mem := remotetest.NewShellMem(nil)
	remotetest.NewShell(mem)
	_, err := Prepare(context.Background(), mem, releaseSpec(t, "20261210T090000Z-aaaaaaa", nil, ReleasePlan{Shared: []string{".env"}}), nil)
	var ms *MissingSharedError
	if !errors.As(err, &ms) || ms.Paths[0] != ".env" {
		t.Fatalf("got %v", err)
	}
}

var _ = io.Discard
var _ = time.Second
