package deploy

import (
	"context"
	"reflect"
	"strings"
	"testing"

	"github.com/rasalas/hoist/internal/gitdiff"
)

func incDel(rel string) Item {
	it := del(rel)
	it.Include = true
	return it
}

func TestEmptiedDirsOnlyCountsIncludeDeletes(t *testing.T) {
	t.Parallel()
	f := newFixture(t, map[string]string{"v/d/new.php": "N"}, map[string]string{
		"www/v/a/x.php": "x", "www/v/a/sub/y.php": "y", // only include deletes: both folders go
		"www/v/b/z.php": "z", "www/v/b/foreign.txt": "theirs", // foreign file: kept
		"www/v/c/w.php":   "w",                       // a delete from git: not proven to be hoist's
		"www/v/d/old.php": "o",                       // an upload lands here
		"www/v/e/q.php":   "q", "www/v/e/stray": "s", // stray is removed first (--clean)
		"www/top.php": "t", // the remote root is never removed
	})
	ups := []Item{f.up("v/d/new.php", gitdiff.Added)}
	dels := []Item{incDel("v/a/x.php"), incDel("v/a/sub/y.php"), incDel("v/b/z.php"), del("v/c/w.php"), incDel("v/d/old.php"), incDel("v/e/q.php"), incDel("top.php")}
	in, err := Inspect(context.Background(), f.srv, "www", append(append([]Item{}, ups...), dels...), nil, f.backup, nil)
	if err != nil {
		t.Fatal(err)
	}
	got := in.EmptiedDirs("www", ups, dels, []string{"www/v/e/stray"}, nil)
	if want := []string{"www/v/a/sub", "www/v/a", "www/v/e"}; !reflect.DeepEqual(got, want) {
		t.Errorf("emptied = %v, want %v", got, want)
	}
	// Without the leftover cleanup, v/e keeps its stray file; deselecting a delete keeps its folder.
	if got := in.EmptiedDirs("www", ups, dels[:1], nil, nil); len(got) != 0 {
		t.Errorf("a folder with a file that stays was emptied: %v", got)
	}
	if got := in.EmptiedDirs("www", nil, dels[1:2], nil, nil); !reflect.DeepEqual(got, []string{"www/v/a/sub"}) {
		t.Errorf("only the sub-folder empties: %v", got)
	}
	// A folder a rollback creates is never emptied.
	if got := in.EmptiedDirs("www", nil, dels[:2], nil, []string{"www/v/a/sub/new"}); len(got) != 0 {
		t.Errorf("emptied a folder that gets a new sub-folder: %v", got)
	}
}

func pruneFixture(t *testing.T, server map[string]string, dels ...Item) (*fixture, *Prepared) {
	t.Helper()
	f := newFixture(t, nil, server)
	spec := Spec{Kind: KindDeploy, Target: "t", RemoteRoot: "www", Temp: true, Backups: Backups{Dir: t.TempDir()}, Deletes: dels}
	p, err := Prepare(context.Background(), f.srv, spec, nil)
	if err != nil {
		t.Fatal(err)
	}
	return f, p
}

func TestIncludeDeletesRemoveEmptiedFoldersAndRollbackRecreatesThem(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f, p := pruneFixture(t, map[string]string{"www/v/pkg/src/a.php": "a", "www/v/pkg/b.php": "b", "www/v/keep.php": "k"},
		incDel("v/pkg/src/a.php"), incDel("v/pkg/b.php"), incDel("v/pkg/gone/missing.php"))
	_ = f.srv.MkdirAll(ctx, "www/v/pkg/gone") // empty already; its file vanished on the server
	if got := p.EmptiedDirs(nil, p.Deletes()); len(got) != 2 {
		t.Fatalf("a folder the inspection did not list is not removed: %v", got)
	}
	f, p = pruneFixture(t, map[string]string{"www/v/pkg/src/a.php": "a", "www/v/pkg/b.php": "b", "www/v/keep.php": "k", "www/v/pkg/gone/.x": "x"},
		incDel("v/pkg/src/a.php"), incDel("v/pkg/b.php"), incDel("v/pkg/gone/.x"))
	appr, err := Authorize(p, all(p, ConfirmInteractive))
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"www/v/pkg/gone", "www/v/pkg/src", "www/v/pkg"}
	if !reflect.DeepEqual(appr.PruneDirs(), want) {
		t.Fatalf("prune = %v", appr.PruneDirs())
	}
	out := Execute(ctx, appr, nil)
	if out.State != Complete || !reflect.DeepEqual(out.RemovedDirs, want) || len(out.Warnings) != 0 {
		t.Fatalf("run: %+v", out)
	}
	for _, d := range want {
		if f.srv.Dirs[d] {
			t.Errorf("%s is still there", d)
		}
	}
	if !f.srv.Dirs["www/v"] {
		t.Error("www/v still holds keep.php and must stay")
	}
	m, err := p.Spec().Backups.Load(p.BackupID())
	if err != nil || !reflect.DeepEqual(m.RemovedDirs, want) {
		t.Fatalf("manifest removed_dirs = %v, %v", m, err)
	}

	// Rollback puts the files back and recreates every removed folder,
	// also when there is nothing to put back in it.
	m.Entries = m.Entries[:2] // as if .x had been gone already
	rp, err := (FilePhase{}).PlanRollback(m, p.BackupDir())
	if err != nil || !reflect.DeepEqual(rp.Mkdirs, []string{"www/v/pkg", "www/v/pkg/src", "www/v/pkg/gone"}) {
		t.Fatalf("rollback plan = %+v, %v", rp, err)
	}
	spec := Spec{Kind: KindRollback, Target: "t", RemoteRoot: "www", Temp: true, Backups: Backups{Dir: t.TempDir()}, Uploads: rp.Uploads, Mkdirs: rp.Mkdirs}
	rb, err := Prepare(ctx, f.srv, spec, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(rb.NewDirs(), []string{"www/v/pkg", "www/v/pkg/gone", "www/v/pkg/src"}) {
		t.Errorf("rollback new dirs = %v", rb.NewDirs())
	}
	ra, err := Authorize(rb, Request{Uploads: rb.Uploads(), Confirm: ConfirmInteractive})
	if err != nil {
		t.Fatal(err)
	}
	if out := Execute(ctx, ra, nil); out.State != Complete {
		t.Fatalf("rollback: %+v", out)
	}
	if mustGet(t, f, "www/v/pkg/src/a.php") != "a" || mustGet(t, f, "www/v/pkg/b.php") != "b" || !f.srv.Dirs["www/v/pkg/gone"] {
		t.Errorf("rollback did not restore the folders: %v %v", f.srv.Paths(), f.srv.Dirs)
	}
}

func TestPruneKeepsFoldersThatGotContent(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f, p := pruneFixture(t, map[string]string{"www/v/pkg/src/a.php": "a", "www/v/keep.php": "k"}, incDel("v/pkg/src/a.php"))
	appr, err := Authorize(p, all(p, ConfirmInteractive))
	if err != nil {
		t.Fatal(err)
	}
	// Someone adds a file after the inspection: the folder and its parent stay.
	_ = f.srv.Upload(ctx, strings.NewReader("theirs"), "www/v/pkg/src/new.php")
	out := Execute(ctx, appr, nil)
	if out.State != Complete || len(out.RemovedDirs) != 0 || len(out.Warnings) != 1 || !strings.Contains(out.Warnings[0], "www/v/pkg/src was not removed") {
		t.Fatalf("run: %+v", out)
	}
	if mustGet(t, f, "www/v/pkg/src/new.php") != "theirs" || !f.srv.Dirs["www/v/pkg"] {
		t.Error("foreign content must stay")
	}

	// Deletes left unarmed remove nothing, so they empty nothing.
	_, p = pruneFixture(t, map[string]string{"www/v/pkg/a.php": "a", "www/v/k.php": "k"}, incDel("v/pkg/a.php"))
	appr, err = Authorize(p, Request{Deletes: p.Deletes(), Confirm: ConfirmInteractive})
	if err != nil || len(appr.PruneDirs()) != 0 {
		t.Errorf("unarmed: %v %v", appr.PruneDirs(), err)
	}
}
