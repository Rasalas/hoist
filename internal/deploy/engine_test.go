package deploy

import (
	"context"
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/rasalas/hoist/internal/gitdiff"
	"github.com/rasalas/hoist/internal/meta"
	"github.com/rasalas/hoist/internal/remote"
	"github.com/rasalas/hoist/internal/remote/remotetest"
)

const sha1 = "0123456789abcdef0123456789abcdef01234567"

func TestParseMarker(t *testing.T) {
	m := &meta.Marker{Schema: 1, Commit: sha1, Branch: "main", DeployedAt: time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC), User: "t", HoistVersion: "1.0", Target: "prod"}
	back, err := meta.ParseMarker(m.Encode())
	if err != nil || !reflect.DeepEqual(back, m) {
		t.Fatalf("round trip = %+v, %v", back, err)
	}
	// Fields added by later versions are ignored.
	if _, err := meta.ParseMarker([]byte(`{"schema":2,"commit":"` + sha1 + `","future":true}`)); err != nil {
		t.Errorf("newer marker: %v", err)
	}
	for name, in := range map[string]string{
		"not json":     `deployed`,
		"short commit": `{"schema":1,"commit":"0123456"}`,
		"no schema":    `{"commit":"` + sha1 + `"}`,
		"upper hex":    `{"schema":1,"commit":"` + strings.ToUpper(sha1) + `"}`,
	} {
		if _, err := meta.ParseMarker([]byte(in)); err == nil {
			t.Errorf("%s: expected error", name)
		}
	}
}

// fixture is a local root, an in-memory server and a backup folder.
type fixture struct {
	t      *testing.T
	local  string
	srv    *remotetest.Mem
	backup string
}

func newFixture(t *testing.T, local, server map[string]string) *fixture {
	f := &fixture{t: t, local: t.TempDir(), srv: remotetest.NewMem(server), backup: t.TempDir()}
	writeFiles(t, f.local, local)
	return f
}

func (f *fixture) up(rel string, kind gitdiff.Kind) Item {
	p := filepath.Join(f.local, filepath.FromSlash(rel))
	fi, err := os.Stat(p)
	if err != nil {
		f.t.Fatal(err)
	}
	return Item{Op: Upload, Kind: kind, Rel: rel, Local: p, Remote: "www/" + rel, Size: fi.Size()}
}

func del(rel string) Item {
	return Item{Op: Delete, Kind: gitdiff.Deleted, Rel: rel, Remote: "www/" + rel}
}

// baseOf expects the given content per relative path ("" absent).
func baseOf(m map[string]string) BaseFunc {
	return func(it Item) (Expect, error) {
		c, ok := m[it.Rel]
		if !ok {
			return ExpectAbsent(), nil
		}
		return ExpectContent([]byte(c)), nil
	}
}

func (f *fixture) job(c remote.Client, ups, dels []Item, base BaseFunc) *Job {
	f.t.Helper()
	in, err := Inspect(context.Background(), c, "www", append(append([]Item{}, ups...), dels...), base, f.backup, nil)
	if err != nil {
		f.t.Fatal(err)
	}
	marker := (&meta.Marker{Schema: 1, Commit: sha1, Target: "t"}).Encode()
	return &Job{RemoteRoot: "www", Uploads: ups, Deletes: dels, Temp: true, Inspection: in, BackupDir: f.backup,
		Manifest: &Manifest{ID: "b1", Kind: KindDeploy, Target: "t", RemoteRoot: "www"}, Marker: marker}
}

func (f *fixture) files() map[string]string {
	out := map[string]string{}
	for _, p := range f.srv.Paths() {
		out[p], _ = f.srv.Get(p)
	}
	return out
}

func TestInspectFindsDrift(t *testing.T) {
	f := newFixture(t,
		map[string]string{"same.php": "new", "ok.php": "v2", "changed.php": "v2", "added.php": "a", "dup.php": "d", "gone.php": "x"},
		map[string]string{"www/same.php": "new", "www/ok.php": "v1", "www/changed.php": "hotfix", "www/dup.php": "other",
			"www/del-ok.php": "keep", "www/del-changed.php": "edited", "www/.x.php.hoist-0a0b0c0d.tmp": "junk"})
	ups := []Item{f.up("same.php", gitdiff.Modified), f.up("ok.php", gitdiff.Modified), f.up("changed.php", gitdiff.Modified),
		f.up("added.php", gitdiff.Added), f.up("dup.php", gitdiff.Added)}
	ups = append(ups, Item{Op: Upload, Kind: gitdiff.Added, Rel: "new/dir/x.php", Local: f.up("gone.php", 0).Local, Remote: "www/new/dir/x.php"})
	dels := []Item{del("del-ok.php"), del("del-changed.php"), del("del-missing.php")}
	base := baseOf(map[string]string{"same.php": "old", "ok.php": "v1", "changed.php": "v1", "del-ok.php": "keep", "del-changed.php": "orig", "del-missing.php": "x"})
	in, err := Inspect(context.Background(), f.srv, "www", append(ups, dels...), base, f.backup, nil)
	if err != nil {
		t.Fatal(err)
	}
	drift := map[string]string{}
	for _, st := range in.Drifted(append(ups, dels...)) {
		drift[st.Item.Rel] = st.Drift
	}
	want := map[string]string{
		"changed.php":     "changed on the server since the base",
		"dup.php":         "already exists on the server with different content",
		"del-changed.php": "changed on the server since the base",
	}
	if !reflect.DeepEqual(drift, want) {
		t.Errorf("drift = %v", drift)
	}
	if st, _ := in.State("www/same.php"); !st.Same {
		t.Error("same.php should be recognized as already deployed")
	}
	if st, _ := in.State("www/ok.php"); !st.Exists || st.Saved != "files/ok.php" {
		t.Errorf("ok.php state = %+v", st)
	}
	if got, _ := os.ReadFile(filepath.Join(f.backup, "files", "changed.php")); string(got) != "hotfix" {
		t.Errorf("backup copy = %q", got)
	}
	if !reflect.DeepEqual(in.Leftovers, []string{"www/.x.php.hoist-0a0b0c0d.tmp"}) {
		t.Errorf("leftovers = %v", in.Leftovers)
	}
	if !reflect.DeepEqual(in.NewDirs, []string{"www/new", "www/new/dir"}) {
		t.Errorf("new dirs = %v", in.NewDirs)
	}
	// Without a known base nothing is drift, but the backup still happens.
	in, _ = Inspect(context.Background(), f.srv, "www", ups, func(Item) (Expect, error) { return Expect{}, nil }, t.TempDir(), nil)
	if len(in.Drifted(ups)) != 0 {
		t.Error("unknown base must not report drift")
	}
}

func TestExecuteSwapsDeletesAndWritesMarkerLast(t *testing.T) {
	f := newFixture(t, map[string]string{"a.php": "A2", "sub/b.php": "B"}, map[string]string{"www/a.php": "A1", "www/old.php": "O", "www/.y.hoist-00000000.tmp": "j"})
	fc := &remotetest.Faults{Client: f.srv}
	job := f.job(fc, []Item{f.up("a.php", gitdiff.Modified), f.up("sub/b.php", gitdiff.Added)}, []Item{del("old.php")}, baseOf(map[string]string{"a.php": "A1", "old.php": "O"}))
	job.Leftovers = job.Inspection.Leftovers
	var stages []Stage
	out := execute(context.Background(), fc, job, func(e Event) {
		if e.Status != Running || e.Bytes == 0 {
			if len(stages) == 0 || stages[len(stages)-1] != e.Stage {
				stages = append(stages, e.Stage)
			}
		}
	})
	if out.State != Complete || out.Err != nil || !Summarize(out.Results).OK() {
		t.Fatalf("outcome = %+v", out)
	}
	got := f.files()
	if got["www/a.php"] != "A2" || got["www/sub/b.php"] != "B" || got["www/old.php"] != "" || !strings.Contains(got["www/.hoist/.htaccess"], "Require all denied") {
		t.Errorf("server = %v", got)
	}
	if m, err := meta.ParseMarker([]byte(got["www/.hoist/deployed.json"])); err != nil || m.Commit != sha1 {
		t.Errorf("marker = %v, %v", m, err)
	}
	for p := range got {
		if meta.IsLeftover(filepath.Base(p)) {
			t.Errorf("temp file left: %s", p)
		}
	}
	if want := []Stage{StageClean, StageUpload, StageRecheck, StageSwap, StageDelete, StageMarker}; !reflect.DeepEqual(stages, want) {
		t.Errorf("stages = %v, want %v", stages, want)
	}
	// All renames come after all uploads, and the marker comes last.
	lastUpload, firstRename, markerAt := -1, -1, -1
	for i, c := range fc.Calls {
		switch {
		case strings.HasPrefix(c, "upload ") && strings.Contains(c, ".hoist-") && !strings.Contains(c, "/.hoist/"):
			lastUpload = i
		case strings.HasPrefix(c, "rename ") && firstRename < 0:
			firstRename = i
		case strings.Contains(c, "deployed.json"):
			markerAt = i
		}
	}
	if !(lastUpload < firstRename && markerAt == len(fc.Calls)-1) {
		t.Errorf("call order: %v", fc.Calls)
	}
	data, _ := os.ReadFile(filepath.Join(f.backup, "manifest.json"))
	var man Manifest
	if err := json.Unmarshal(data, &man); err != nil || man.State != StateDeployed || len(man.Entries) != 3 {
		t.Fatalf("manifest = %s", data)
	}
	actions := []string{}
	for _, e := range man.Entries {
		actions = append(actions, e.Path+":"+e.Action)
	}
	if strings.Join(actions, ",") != "a.php:overwrite,sub/b.php:create,old.php:delete" || man.Entries[0].NewSHA256 == "" || man.Entries[0].SHA256 == "" {
		t.Errorf("entries = %+v", man.Entries)
	}
	if !reflect.DeepEqual(man.CreatedDirs, []string{"www/sub"}) {
		t.Errorf("created dirs = %v", man.CreatedDirs)
	}
}

func TestPhase1FailureLeavesServerUntouched(t *testing.T) {
	f := newFixture(t, map[string]string{"a.php": "A2", "n/b.php": "B", "c.php": "C"}, map[string]string{"www/a.php": "A1", "www/old.php": "O"})
	before := f.files()
	fc := &remotetest.Faults{Client: f.srv, OnUpload: func(p string) error {
		if strings.Contains(p, ".c.php.hoist-") {
			return remotetest.ErrInjected
		}
		return nil
	}}
	job := f.job(fc, []Item{f.up("a.php", gitdiff.Modified), f.up("c.php", gitdiff.Added), f.up("n/b.php", gitdiff.Added)}, []Item{del("old.php")}, nil)
	out := execute(context.Background(), fc, job, nil)
	if out.State != Unchanged || out.Stage != StageUpload || out.Live() {
		t.Fatalf("outcome = %+v", out)
	}
	if got := f.files(); !reflect.DeepEqual(got, before) {
		t.Errorf("server changed:\nbefore %v\nafter  %v", before, got)
	}
	if f.srv.Dirs["www/n"] {
		t.Error("folder created for a temp file was not removed")
	}
	statuses := []Status{}
	for _, r := range out.Results {
		statuses = append(statuses, r.Status)
	}
	if !reflect.DeepEqual(statuses, []Status{Skipped, Failed, Skipped, Skipped}) {
		t.Errorf("statuses = %v", statuses)
	}
}

func TestCancelDuringPhase1ChangesNothing(t *testing.T) {
	f := newFixture(t, map[string]string{"a.php": "A2", "b.php": "B"}, map[string]string{"www/a.php": "A1"})
	before := f.files()
	ctx, cancel := context.WithCancel(context.Background())
	job := f.job(f.srv, []Item{f.up("a.php", gitdiff.Modified), f.up("b.php", gitdiff.Added)}, nil, nil)
	out := execute(ctx, f.srv, job, func(e Event) {
		if e.Stage == StageUpload && e.Status == Staged {
			cancel()
		}
	})
	if out.State != Unchanged || !reflect.DeepEqual(f.files(), before) {
		t.Errorf("outcome %v, server %v", out.State, f.files())
	}
}

func TestPhase2FailureRestoresSwappedFiles(t *testing.T) {
	f := newFixture(t, map[string]string{"a.php": "A2", "b.php": "B2", "c.php": "C", "d/e.php": "E"},
		map[string]string{"www/a.php": "A1", "www/b.php": "B1", "www/old.php": "O", "www/.hoist/deployed.json": "previous"})
	before := f.files()
	fc := &remotetest.Faults{Client: f.srv}
	fc.OnRename = func(from, to string) error {
		if strings.HasSuffix(to, "/c.php") {
			return remotetest.ErrInjected
		}
		return nil
	}
	job := f.job(fc, []Item{f.up("a.php", gitdiff.Modified), f.up("b.php", gitdiff.Modified), f.up("c.php", gitdiff.Added), f.up("d/e.php", gitdiff.Added)}, []Item{del("old.php")}, nil)
	out := execute(context.Background(), fc, job, nil)
	if out.State != Restored || out.Stage != StageSwap || len(out.RestoreErrs) != 0 || out.Live() {
		t.Fatalf("outcome = %+v", out)
	}
	if got := f.files(); !reflect.DeepEqual(got, before) {
		t.Errorf("not restored:\nbefore %v\nafter  %v", before, got)
	}
	statuses := []Status{}
	for _, r := range out.Results {
		statuses = append(statuses, r.Status)
	}
	if !reflect.DeepEqual(statuses, []Status{RolledBack, RolledBack, Failed, Skipped, Skipped}) {
		t.Errorf("statuses = %v", statuses)
	}
	data, _ := os.ReadFile(filepath.Join(f.backup, "manifest.json"))
	if !strings.Contains(string(data), `"state": "restored"`) {
		t.Errorf("manifest: %s", data)
	}
}

func TestDeleteFailureRestoresEverything(t *testing.T) {
	f := newFixture(t, map[string]string{"a.php": "A2"}, map[string]string{"www/a.php": "A1", "www/x.php": "X", "www/y.php": "Y"})
	before := f.files()
	fc := &remotetest.Faults{Client: f.srv, OnRemove: func(p string) error {
		if p == "www/y.php" {
			return remotetest.ErrInjected
		}
		return nil
	}}
	job := f.job(fc, []Item{f.up("a.php", gitdiff.Modified)}, []Item{del("x.php"), del("y.php")}, nil)
	out := execute(context.Background(), fc, job, nil)
	if out.State != Restored || out.Stage != StageDelete {
		t.Fatalf("outcome = %+v", out)
	}
	if got := f.files(); !reflect.DeepEqual(got, before) {
		t.Errorf("not restored:\nbefore %v\nafter  %v", before, got)
	}
}

func TestFailedRestoreIsInconsistent(t *testing.T) {
	f := newFixture(t, map[string]string{"a.php": "A2", "b.php": "B2"}, map[string]string{"www/a.php": "A1", "www/b.php": "B1"})
	fc := &remotetest.Faults{Client: f.srv}
	swapped := false
	fc.OnRename = func(from, to string) error {
		if strings.HasSuffix(to, "/b.php") {
			swapped = true
			return remotetest.ErrInjected
		}
		return nil
	}
	fc.OnUpload = func(p string) error {
		if swapped { // putting a.php back fails too
			return remotetest.ErrInjected
		}
		return nil
	}
	job := f.job(fc, []Item{f.up("a.php", gitdiff.Modified), f.up("b.php", gitdiff.Modified)}, nil, nil)
	out := execute(context.Background(), fc, job, nil)
	if out.State != Inconsistent || len(out.RestoreErrs) != 1 || !out.Live() {
		t.Fatalf("outcome = %+v", out)
	}
}

func TestMarkerFailureKeepsFilesLive(t *testing.T) {
	f := newFixture(t, map[string]string{"a.php": "A2"}, map[string]string{"www/a.php": "A1"})
	// The marker goes to a temp name first, so match the name anywhere in the path.
	fc := &remotetest.Faults{Client: f.srv, OnUpload: func(p string) error {
		if strings.Contains(p, "deployed.json") {
			return remotetest.ErrInjected
		}
		return nil
	}}
	job := f.job(fc, []Item{f.up("a.php", gitdiff.Modified)}, nil, nil)
	out := execute(context.Background(), fc, job, nil)
	if out.State != MarkerFailed || !out.Live() {
		t.Fatalf("outcome = %+v", out)
	}
	if got, _ := f.srv.Get("www/a.php"); got != "A2" {
		t.Errorf("a.php = %q", got)
	}
}

func TestWithoutTempFilesFailureStillRestores(t *testing.T) {
	f := newFixture(t, map[string]string{"a.php": "A2", "b.php": "B2"}, map[string]string{"www/a.php": "A1", "www/b.php": "B1"})
	before := f.files()
	failed := false
	fc := &remotetest.Faults{Client: f.srv, OnUpload: func(p string) error {
		if p == "www/b.php" && !failed {
			failed = true
			return remotetest.ErrInjected
		}
		return nil
	}}
	job := f.job(fc, []Item{f.up("a.php", gitdiff.Modified), f.up("b.php", gitdiff.Modified)}, nil, nil)
	job.Temp = false
	out := execute(context.Background(), fc, job, nil)
	if out.State != Restored || !reflect.DeepEqual(f.files(), before) {
		t.Errorf("outcome %v, server %v", out.State, f.files())
	}
}

func TestBackupsListAndLatest(t *testing.T) {
	b := Backups{Dir: filepath.Join(t.TempDir(), "backups")}
	now := time.Date(2026, 12, 10, 9, 30, 0, 0, time.UTC)
	mk := func(target, kind, state, rolledBy string) string {
		id, dir, err := b.Create(now, target)
		if err != nil {
			t.Fatal(err)
		}
		if err := SaveManifest(dir, &Manifest{ID: id, Kind: kind, Target: target, State: state, RolledBackBy: rolledBy}); err != nil {
			t.Fatal(err)
		}
		return id
	}
	first := mk("prod", KindDeploy, StateDeployed, "")
	second := mk("prod", KindDeploy, StateDeployed, "")
	mk("prod", KindDeploy, StateUnchanged, "")
	mk("prod", KindRollback, StateDeployed, "")
	mk("staging", KindDeploy, StateDeployed, "")
	if first != "20261210T093000Z-prod" || second != "20261210T093000Z-prod-2" {
		t.Errorf("ids = %s, %s", first, second)
	}
	if gi, _ := os.ReadFile(filepath.Join(b.Dir, ".gitignore")); string(gi) != "*\n" {
		t.Errorf(".gitignore = %q", gi)
	}
	all, _ := b.List("prod")
	if len(all) != 4 {
		t.Errorf("list = %d", len(all))
	}
	if m, err := b.Latest("prod"); err != nil || m.ID != second {
		t.Fatalf("latest = %v, %v", m, err)
	}
	m, _ := b.Load(second)
	m.RolledBackBy = "x"
	_ = b.Save(m)
	if m, _ := b.Latest("prod"); m.ID != first {
		t.Errorf("latest after rollback = %s", m.ID)
	}
	if _, err := b.Load("../etc"); err == nil {
		t.Error("path traversal in backup id")
	}
	if _, err := b.Latest("nope"); err == nil {
		t.Error("expected no backup error")
	}
}

func TestRollbackRestoresOriginalState(t *testing.T) {
	prev := `{"schema":1,"commit":"` + sha1 + `"}`
	f := newFixture(t, map[string]string{"a.php": "A2", "n/b.php": "B"},
		map[string]string{"www/a.php": "A1", "www/old.php": "O", "www/keep.php": "K", "www/.hoist/deployed.json": prev})
	before := f.files()
	job := f.job(f.srv, []Item{f.up("a.php", gitdiff.Modified), f.up("n/b.php", gitdiff.Added)}, []Item{del("old.php"), del("never-there.php")}, nil)
	_, raw, _ := meta.Store{C: f.srv, Root: "www"}.ReadMarker(context.Background())
	job.Manifest.HadMarker, job.Manifest.PreviousMarker = raw != nil, raw
	if out := execute(context.Background(), f.srv, job, nil); out.State != Complete {
		t.Fatalf("deploy: %+v", out)
	}

	m := job.Manifest
	rp, err := (FilePhase{}).PlanRollback(m, f.backup)
	if err != nil {
		t.Fatal(err)
	}
	if rels(rp.Uploads)[0] != "a.php" || len(rp.Uploads) != 2 || !reflect.DeepEqual(rels(rp.Deletes), []string{"n/b.php"}) || rp.RemoveMarker {
		t.Fatalf("plan = %+v", rp)
	}
	expect := func(it Item) (Expect, error) { return rp.Expect[it.Remote], nil }
	rb := t.TempDir()
	in, err := Inspect(context.Background(), f.srv, "www", append(append([]Item{}, rp.Uploads...), rp.Deletes...), expect, rb, nil)
	if err != nil {
		t.Fatal(err)
	}
	if d := in.Drifted(append(rp.Uploads, rp.Deletes...)); len(d) != 0 {
		t.Fatalf("unexpected drift: %+v", d)
	}
	out := execute(context.Background(), f.srv, &Job{RemoteRoot: "www", Uploads: rp.Uploads, Deletes: rp.Deletes, Temp: true, Inspection: in,
		BackupDir: rb, Manifest: &Manifest{ID: "rb", Kind: KindRollback}, Marker: rp.Marker, RemoveDirs: rp.RemoveDirs}, nil)
	if out.State != Complete {
		t.Fatalf("rollback: %+v", out)
	}
	after := f.files()
	delete(after, "www/.hoist/.htaccess") // stays: it only protects the marker folder
	if !reflect.DeepEqual(after, before) {
		t.Errorf("rollback did not restore:\nbefore %v\nafter  %v", before, after)
	}
	if f.srv.Dirs["www/n"] {
		t.Error("folder created by the deploy should be gone")
	}

	// Someone edits a file after the deploy: the rollback reports drift.
	job2 := f.job(f.srv, []Item{f.up("a.php", gitdiff.Modified)}, nil, nil)
	job2.BackupDir = t.TempDir()
	job2.Inspection, _ = Inspect(context.Background(), f.srv, "www", job2.Uploads, nil, job2.BackupDir, nil)
	execute(context.Background(), f.srv, job2, nil)
	_ = f.srv.Upload(context.Background(), strings.NewReader("hotfix"), "www/a.php")
	rp, _ = (FilePhase{}).PlanRollback(job2.Manifest, job2.BackupDir)
	in, _ = Inspect(context.Background(), f.srv, "www", rp.Uploads, func(it Item) (Expect, error) { return rp.Expect[it.Remote], nil }, t.TempDir(), nil)
	if d := in.Drifted(rp.Uploads); len(d) != 1 {
		t.Errorf("drift after a hotfix = %+v", d)
	}

	// A damaged backup copy is refused.
	if err := os.WriteFile(filepath.Join(job2.BackupDir, "files", "a.php"), []byte("tampered"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := (FilePhase{}).PlanRollback(job2.Manifest, job2.BackupDir); err == nil || !strings.Contains(err.Error(), "damaged") {
		t.Errorf("damaged backup: %v", err)
	}
}

func TestBackupsAreOwnerOnly(t *testing.T) {
	b := Backups{Dir: filepath.Join(t.TempDir(), "backups")}
	if err := os.MkdirAll(b.Dir, 0o755); err != nil {
		t.Fatal(err)
	}
	_, dir, err := b.Create(time.Now(), "prod")
	if err != nil {
		t.Fatal(err)
	}
	srv := remotetest.NewMem(map[string]string{"www/App/Config.php": "secret"})
	dest := filepath.Join(dir, "files", "App", "Config.php")
	if _, _, err := download(context.Background(), srv, "www/App/Config.php", dest); err != nil {
		t.Fatal(err)
	}
	for p, want := range map[string]fs.FileMode{b.Dir: 0o700, dir: 0o700, filepath.Dir(dest): 0o700, dest: 0o600} {
		st, err := os.Stat(p)
		if err != nil {
			t.Fatal(err)
		}
		if st.Mode().Perm() != want {
			t.Errorf("%s: mode %v, want %v", p, st.Mode().Perm(), want)
		}
	}
}

func TestMkdirIsRecordedAndRolledBackWhileEmpty(t *testing.T) {
	f := newFixture(t, nil, map[string]string{"www/a.php": "A", "www/file": "F"})
	if _, err := InspectDirs(context.Background(), f.srv, []string{"www/file/sub"}); err == nil {
		t.Error("a file in the way should be an error")
	}
	in, err := InspectDirs(context.Background(), f.srv, []string{"www/new/deep"})
	if err != nil || !reflect.DeepEqual(in.NewDirs, []string{"www/new", "www/new/deep"}) {
		t.Fatalf("new dirs = %v, %v", in, err)
	}
	m := &Manifest{ID: "m1", Kind: KindMkdir, Target: "t", RemoteRoot: "www"}
	out := execute(context.Background(), f.srv, &Job{RemoteRoot: "www", Inspection: in, BackupDir: f.backup, Manifest: m,
		Mkdirs: []string{"www/new/deep"}}, nil)
	if out.State != Complete || !f.srv.Dirs["www/new/deep"] {
		t.Fatalf("mkdir: %+v", out)
	}
	rp, err := (FilePhase{}).PlanRollback(m, f.backup)
	if err != nil || !reflect.DeepEqual(rp.RemoveDirs, []string{"www/new/deep", "www/new"}) {
		t.Fatalf("rollback plan = %+v, %v", rp, err)
	}
	_ = f.srv.Upload(context.Background(), strings.NewReader("x"), "www/new/keep.txt")
	out = execute(context.Background(), f.srv, &Job{RemoteRoot: "www", Inspection: &Inspection{}, BackupDir: t.TempDir(),
		Manifest: &Manifest{ID: "rb", Kind: KindRollback}, RemoveDirs: rp.RemoveDirs}, nil)
	if out.State != Complete || f.srv.Dirs["www/new/deep"] || !f.srv.Dirs["www/new"] {
		t.Errorf("rollback should remove only the empty folder: %+v %v", out, f.srv.Dirs)
	}
}
