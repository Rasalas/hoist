package cmd

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rasalas/hoist/internal/app"
	"github.com/rasalas/hoist/internal/task"
	"github.com/rasalas/hoist/internal/ui/presenter"
)

// conflicted is a file with one unresolved conflict block on line 2.
const conflicted = "a\n<<<<<<< yours\nB\n=======\nX\n>>>>>>> server (web)\nc\n"

func wantConflict(t *testing.T, out, errOut string, code int, path string) {
	t.Helper()
	if code != exitUsage || !strings.Contains(out, "1 file has unresolved conflict markers") || !strings.Contains(out, path+"  line 2") ||
		!strings.Contains(out, "--allow-conflict-markers") {
		t.Fatalf("code %d\n%s\n%s", code, out, errOut)
	}
}

// A committed file, an uncommitted one and an explicit path all stop --yes;
// --force is about the server's version and does not help.
func TestPushStopsAtConflictMarkers(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		commit bool
		args   []string
	}{
		{"committed", true, nil},
		{"force", true, []string{"--force"}},
		{"uncommitted", false, []string{"-u"}},
		{"paths", false, []string{"index.php"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir := project(t, "staging")
			mem := fakeServer(t, atBase())
			if tc.commit {
				commitChange(t, dir, "index.php", conflicted)
			} else {
				write(t, dir, "index.php", conflicted)
			}
			out, errOut, code := run(t, dir, append([]string{"push", "--yes"}, tc.args...)...)
			wantConflict(t, out, errOut, code, "index.php")
			if !strings.Contains(out, "resolve the markers in the file, then run hoist push again") || !strings.Contains(out, "nothing was changed") {
				t.Errorf("output:\n%s", out)
			}
			if got := mustGet(t, mem, "/www/index.php"); got != "v1" {
				t.Errorf("index.php = %q", got)
			}
			if _, ok := mem.Get("/www/.hoist/deployed.json"); ok {
				t.Error("a refused push wrote the marker")
			}
		})
	}
}

// A file the server lacks is read only for the check.
func TestPushStopsAtConflictMarkersInANewFile(t *testing.T) {
	t.Parallel()
	dir := project(t, "staging")
	mem := fakeServer(t, atBase())
	commitChange(t, dir, "coupons.php", conflicted)
	out, errOut, code := run(t, dir, "push", "--yes", "--json")
	var doc struct {
		Result    string `json:"result"`
		ExitCode  int    `json:"exit_code"`
		Conflicts []struct {
			Path string `json:"path"`
			Line int    `json:"line"`
		} `json:"conflicts"`
	}
	if err := json.Unmarshal([]byte(out), &doc); err != nil || code != exitUsage {
		t.Fatalf("code %d %v\n%s\n%s", code, err, out, errOut)
	}
	if doc.Result != "conflict" || doc.ExitCode != exitUsage || len(doc.Conflicts) != 1 || doc.Conflicts[0].Path != "coupons.php" || doc.Conflicts[0].Line != 2 {
		t.Errorf("%+v", doc)
	}
	if got := mustGet(t, mem, "/www/index.php"); got != "v1" {
		t.Errorf("index.php = %q", got)
	}
}

func TestPushOfMarkersOnPurpose(t *testing.T) {
	t.Parallel()
	t.Run("flag", func(t *testing.T) {
		t.Parallel()
		dir := project(t, "staging")
		mem := fakeServer(t, atBase())
		commitChange(t, dir, "index.php", conflicted)
		if out, errOut, code := run(t, dir, "push", "--yes", "--allow-conflict-markers"); code != 0 {
			t.Fatalf("code %d\n%s\n%s", code, out, errOut)
		}
		if got := mustGet(t, mem, "/www/index.php"); got != conflicted {
			t.Errorf("index.php = %q", got)
		}
	})
	t.Run("config", func(t *testing.T) {
		t.Parallel()
		dir := project(t, "staging")
		mem := fakeServer(t, atBase())
		cfg := readLocal(t, dir, ".hoist/config.toml")
		write(t, dir, ".hoist/config.toml", cfg+"allow_conflict_markers = [\"/docs/\"]\n")
		_ = os.MkdirAll(filepath.Join(dir, "docs"), 0o755)
		commitChange(t, dir, "docs/git.txt", conflicted)
		if out, errOut, code := run(t, dir, "push", "--yes"); code != 0 {
			t.Fatalf("code %d\n%s\n%s", code, out, errOut)
		}
		if got := mustGet(t, mem, "/www/docs/git.txt"); got != conflicted {
			t.Errorf("docs/git.txt = %q", got)
		}
		commitChange(t, dir, "index.php", conflicted)
		out, errOut, code := run(t, dir, "push", "--yes")
		wantConflict(t, out, errOut, code, "index.php")
	})
}

// Headings and rules that look a little like markers go through.
func TestPushOfAMarkdownHeading(t *testing.T) {
	t.Parallel()
	dir := project(t, "staging")
	mem := fakeServer(t, atBase())
	const text = "Coupons\n=======\n\n<<<<<<< is how a conflict starts.\n"
	commitChange(t, dir, "readme.md", text)
	if out, errOut, code := run(t, dir, "push", "--yes"); code != 0 {
		t.Fatalf("code %d\n%s\n%s", code, out, errOut)
	}
	if got := mustGet(t, mem, "/www/readme.md"); got != text {
		t.Errorf("readme.md = %q", got)
	}
}

func TestPushOnLiveStopsAtConflictMarkers(t *testing.T) {
	t.Parallel()
	dir := project(t, "")
	mem := fakeServer(t, atBase())
	commitChange(t, dir, "index.php", conflicted)
	if out, errOut, code := run(t, dir, "push"); code != exitUsage || !strings.Contains(out+errOut, "refusing to run hoist push on a LIVE target without a terminal") {
		t.Fatalf("code %d\n%s\n%s", code, out, errOut)
	}
	out, errOut, code := run(t, dir, "push", "--plan")
	wantConflict(t, out, errOut, code, "index.php")
	if got := mustGet(t, mem, "/www/index.php"); got != "v1" {
		t.Errorf("index.php = %q", got)
	}
	if plans, _ := filepath.Glob(filepath.Join(dir, ".hoist/plans/*")); len(plans) != 0 {
		t.Errorf("saved %v", plans)
	}
}

// --allow-conflict-markers is part of the plan; --apply runs it as reviewed.
func TestApplyOfAPlanWithConflictMarkers(t *testing.T) {
	t.Parallel()
	dir := project(t, "")
	mem := fakeServer(t, atBase())
	commitChange(t, dir, "index.php", conflicted)
	id := savePlan(t, dir, "--allow-conflict-markers")
	if out, errOut, code := run(t, dir, "push", "--apply", id); code != 0 {
		t.Fatalf("code %d\n%s\n%s", code, out, errOut)
	}
	if got := mustGet(t, mem, "/www/index.php"); got != conflicted {
		t.Errorf("index.php = %q", got)
	}
}

// A plan a hoist without the check saved is refused when it is applied.
func TestApplyStopsAtConflictMarkers(t *testing.T) {
	t.Parallel()
	dir := project(t, "")
	mem := fakeServer(t, atBase())
	commitChange(t, dir, "index.php", conflicted)
	id := savePlan(t, dir, "--allow-conflict-markers")
	files, _ := filepath.Glob(filepath.Join(dir, ".hoist/plans", id+"*"))
	if len(files) != 1 {
		t.Fatalf("plans %v", files)
	}
	b, err := os.ReadFile(files[0])
	if err != nil {
		t.Fatal(err)
	}
	old := bytes.Replace(b, []byte(`"allow_conflict_markers": true`), []byte(`"allow_conflict_markers": false`), 1)
	if bytes.Equal(old, b) {
		t.Fatalf("the plan does not record the flag:\n%s", b)
	}
	if err := os.WriteFile(files[0], old, 0o600); err != nil {
		t.Fatal(err)
	}
	out, errOut, code := run(t, dir, "push", "--apply", id)
	wantConflict(t, out, errOut, code, "index.php")
	if got := mustGet(t, mem, "/www/index.php"); got != "v1" {
		t.Errorf("index.php = %q", got)
	}
}

func TestPushStopsAtConflictMarkersInAnInclude(t *testing.T) {
	t.Parallel()
	dir := project(t, "staging")
	mem := fakeServer(t, atBase())
	write(t, dir, ".hoist/config.toml", readLocal(t, dir, ".hoist/config.toml")+"include = [\"/dist/\"]\n")
	write(t, dir, ".gitignore", "dist/\n")
	write(t, dir, "dist/app.js", conflicted)
	out, errOut, code := run(t, dir, "push", "--yes")
	wantConflict(t, out, errOut, code, "dist/app.js")
	if _, ok := mem.Get("/www/dist/app.js"); ok {
		t.Error("the include was uploaded")
	}
}

// selector answers the review with every file but the conflicted ones.
type selector struct {
	app.Interactor
	seen *app.Review
}

func (s selector) Review(_ context.Context, r app.Review) (app.Selection, bool, error) {
	*s.seen = r
	sel := app.Selection{Files: make([]bool, len(r.Plan.Files)), Deletes: make([]bool, len(r.Plan.Deletes))}
	for i, f := range r.Plan.Files {
		sel.Files[i] = !f.Off && f.Conflict == 0
	}
	return sel, true, nil
}

func reviewWith(t *testing.T, dir string, ask func(app.Interactor) app.Interactor, o app.PushOptions) (string, error) {
	t.Helper()
	rt := *testRuntime(t)
	var out bytes.Buffer
	rt.Stdout, rt.Stderr, rt.Dir = &out, &out, dir
	pr, ix := presenter.New(&rt, presenter.Options{})
	err := (&app.App{RT: &rt, Out: pr, Ask: ask(ix)}).Push(context.Background(), o)
	return out.String(), err
}

// The review gets the line; without the file the push is partial, so the
// marker stays and the next push plans the file again.
func TestReviewWithoutTheConflictedFile(t *testing.T) {
	t.Parallel()
	dir := project(t, "staging")
	mem := fakeServer(t, atBase())
	commitChange(t, dir, "coupons.php", conflicted)
	var seen app.Review
	out, err := reviewWith(t, dir, func(ix app.Interactor) app.Interactor { return selector{ix, &seen} }, app.PushOptions{})
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	for _, f := range seen.Plan.Files {
		if want := map[string]int{"coupons.php": 2}[f.Path]; f.Conflict != want || f.Off {
			t.Errorf("%s: conflict %d, off %v", f.Path, f.Conflict, f.Off)
		}
	}
	if got := mustGet(t, mem, "/www/index.php"); got != "v2" {
		t.Errorf("index.php = %q", got)
	}
	if _, ok := mem.Get("/www/coupons.php"); ok {
		t.Error("coupons.php was uploaded")
	}
	if _, ok := mem.Get("/www/.hoist/deployed.json"); ok {
		t.Error("a partial push moved the marker")
	}
	commitChange(t, dir, "coupons.php", "a\nB\nc\n")
	if out, errOut, code := run(t, dir, "push", "--yes"); code != 0 {
		t.Fatalf("code %d\n%s\n%s", code, out, errOut)
	}
	if got := mustGet(t, mem, "/www/coupons.php"); got != "a\nB\nc\n" {
		t.Errorf("coupons.php = %q", got)
	}
}

// A review that answers yes all the same does not get past the gate.
func TestReviewCannotUploadAConflictedFile(t *testing.T) {
	t.Parallel()
	dir := project(t, "staging")
	mem := fakeServer(t, atBase())
	commitChange(t, dir, "index.php", conflicted)
	out, err := reviewWith(t, dir, func(ix app.Interactor) app.Interactor { return reviewer{ix} }, app.PushOptions{Force: true})
	var e *app.ExitError
	if !errors.As(err, &e) || e.Code != app.ExitUsage || !strings.Contains(out, "index.php  line 2") {
		t.Fatalf("%v\n%s", err, out)
	}
	if got := mustGet(t, mem, "/www/index.php"); got != "v1" {
		t.Errorf("index.php = %q", got)
	}
}

func TestReleaseStopsAtConflictMarkers(t *testing.T) {
	t.Parallel()
	dir := sshProject(t, "")
	mem, _ := releaseServer(t, nil)
	if out, errOut, code := run(t, dir, "push", "--yes"); code != 0 {
		t.Fatalf("first push: code %d\n%s\n%s", code, out, errOut)
	}
	live := currentRelease(t, mem)
	commitChange(t, dir, "index.php", conflicted)
	out, errOut, code := run(t, dir, "push", "--yes")
	wantConflict(t, out, errOut, code, "index.php")
	if !strings.Contains(out, "and commit, or push the working tree with -u") {
		t.Errorf("a release is built from a commit:\n%s", out)
	}
	if got := currentRelease(t, mem); got != live {
		t.Errorf("current = %s, want %s", got, live)
	}
	if out, errOut, code := run(t, dir, "push", "--yes", "--allow-conflict-markers"); code != 0 {
		t.Fatalf("code %d\n%s\n%s", code, out, errOut)
	}
	if got := mustGet(t, mem.Mem, "/www/current/index.php"); got != conflicted {
		t.Errorf("index.php = %q", got)
	}
	// The live release has the file already: it is no upload of the next one.
	commitChange(t, dir, "other.php", "x")
	if out, errOut, code := run(t, dir, "push", "--yes"); code != 0 {
		t.Fatalf("code %d\n%s\n%s", code, out, errOut)
	}
}

// What the build writes is checked before the first upload.
func TestReleaseStopsAtConflictMarkersInTheBuild(t *testing.T) {
	t.Parallel()
	dir := sshProject(t, "[targets.web.build]\ntasks = [\"assets\"]\ninclude = [\"/dist/\"]\n[tasks.assets]\nrun = \"build-assets\"\nwhere = \"local\"\n")
	commitChange(t, dir, ".gitignore", "dist/\n")
	mem, _ := releaseServer(t, nil)
	testRuntime(t).RunLocal = func(_ context.Context, c task.LocalCommand) (int, error) {
		if err := os.MkdirAll(filepath.Join(c.Dir, "dist"), 0o755); err != nil {
			return 1, err
		}
		return 0, os.WriteFile(filepath.Join(c.Dir, "dist", "app.js"), []byte(conflicted), 0o644)
	}
	out, errOut, code := run(t, dir, "push", "--yes")
	wantConflict(t, out, errOut, code, "dist/app.js")
	if !strings.Contains(out, "Stopped after the build") || currentRelease(t, mem) != "" {
		t.Errorf("current %q\n%s", currentRelease(t, mem), out)
	}
}

// Rollback puts back what the server had, markers or not.
func TestRollbackIsNotChecked(t *testing.T) {
	t.Parallel()
	dir := project(t, "staging")
	mem := fakeServer(t, map[string]string{"/www/index.php": conflicted, "/www/old.php": "x"})
	if out, errOut, code := run(t, dir, "push", "--yes", "--force"); code != 0 {
		t.Fatalf("push: code %d\n%s\n%s", code, out, errOut)
	}
	if out, errOut, code := run(t, dir, "rollback", "--yes"); code != 0 {
		t.Fatalf("rollback: code %d\n%s\n%s", code, out, errOut)
	}
	if got := mustGet(t, mem, "/www/index.php"); got != conflicted {
		t.Errorf("index.php = %q", got)
	}
}

// hoist edit keeps the copy it refuses; --from takes it up again.
func TestEditStopsAtConflictMarkers(t *testing.T) {
	t.Parallel()
	dir := project(t, "staging")
	mem := fakeServer(t, editServer())
	write(t, dir, "merged.txt", conflicted)
	for _, answers := range [][]string{nil, {"u"}} { // --yes, and the line prompt
		tmp := editEnv(t, leaveAlone, answers...)
		args := []string{"--plain", "edit", ".htaccess", "--from", "merged.txt"}
		if answers == nil {
			args = append(args, "--yes")
		}
		out, errOut, code := run(t, dir, args...)
		wantConflict(t, out, errOut, code, ".htaccess")
		if got := mustGet(t, mem, "/www/.htaccess"); got != "Deny from all\n" {
			t.Errorf(".htaccess = %q", got)
		}
		l := leftovers(t, tmp)
		if len(l) != 1 || !strings.Contains(out, filepath.Join(l[0], ".htaccess")) {
			t.Fatalf("kept %v\n%s", l, out)
		}
		if b, _ := os.ReadFile(filepath.Join(l[0], ".htaccess")); string(b) != conflicted {
			t.Errorf("kept copy %q", b)
		}
	}
	editEnv(t, leaveAlone)
	if out, errOut, code := run(t, dir, "--plain", "edit", ".htaccess", "--from", "merged.txt", "--yes", "--allow-conflict-markers"); code != 0 {
		t.Fatalf("code %d\n%s\n%s", code, out, errOut)
	}
	if got := mustGet(t, mem, "/www/.htaccess"); got != conflicted {
		t.Errorf(".htaccess = %q", got)
	}
}
