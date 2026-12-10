package cmd

import (
	"bytes"
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rasalas/hoist/internal/app"
	"github.com/rasalas/hoist/internal/meta"
	"github.com/rasalas/hoist/internal/remote/remotetest"
	"github.com/rasalas/hoist/internal/ui/presenter"
)

func marker(t *testing.T, mem *remotetest.Mem) *meta.Marker {
	t.Helper()
	m, err := meta.ParseMarker([]byte(mustGet(t, mem, "/www/.hoist/deployed.json")))
	if err != nil {
		t.Fatal(err)
	}
	return m
}

// uncommittedPush uploads a dirty index.php and an untracked test.php with -u.
func uncommittedPush(t *testing.T) (string, *remotetest.Mem) {
	t.Helper()
	dir := project(t, "staging")
	mem := fakeServer(t, atBase())
	write(t, dir, "index.php", "v3-wip")
	write(t, dir, "test.php", "probe")
	if out, errOut, code := run(t, dir, "push", "--yes", "--delete", "-u"); code != 0 {
		t.Fatalf("push -u: code %d\n%s\n%s", code, out, errOut)
	}
	m := marker(t, mem)
	if !m.Uncommitted || strings.Join(m.Overlay, ",") != "index.php,test.php" || m.OverlayFiles["test.php"].Size != 5 {
		t.Fatalf("marker after push -u: %+v", m)
	}
	return dir, mem
}

func TestUncommittedUploadsAreListedAndCleanedUpByTheNextPush(t *testing.T) {
	t.Parallel()
	dir, mem := uncommittedPush(t)

	out, errOut, code := run(t, dir, "status")
	if code != 0 || !strings.Contains(out, "+ 2 uncommitted files: index.php, test.php") || !strings.Contains(out, "(was uncommitted)") ||
		!strings.Contains(out, "uploaded uncommitted, not in git") || !strings.Contains(out, "the next push offers to delete it, deselected") {
		t.Fatalf("status: code %d\n%s\n%s", code, out, errOut)
	}
	out, _, _ = run(t, dir, "status", "--json")
	var st struct {
		Marker  struct{ Overlay []string }
		Overlay []struct {
			Path, Kind string
			Overlay    bool
		}
	}
	if err := json.Unmarshal([]byte(out), &st); err != nil || len(st.Marker.Overlay) != 2 || len(st.Overlay) != 2 ||
		st.Overlay[0].Path != "index.php" || st.Overlay[0].Kind != "M" || st.Overlay[1].Kind != "D" || !st.Overlay[1].Overlay {
		t.Fatalf("status --json: %+v %v\n%s", st, err, out)
	}

	// The working tree goes back to HEAD; test.php stays untracked.
	git(t, dir, "checkout", "index.php")
	out, errOut, code = run(t, dir, "push", "--yes")
	if code != 0 {
		t.Fatalf("push: code %d\n%s\n%s", code, out, errOut)
	}
	if got := mustGet(t, mem, "/www/index.php"); got != "v2" {
		t.Errorf("index.php = %q, want the committed v2", got)
	}
	if got := mustGet(t, mem, "/www/test.php"); got != "probe" {
		t.Errorf("--yes deleted test.php: %q", got)
	}
	if !strings.Contains(out, "offered again until a person reviews a push") || strings.Contains(out, "not in this plan") {
		t.Errorf("push --yes should explain the kept file:\n%s", out)
	}
	// Without a person the untracked file stays listed.
	if m := marker(t, mem); strings.Join(m.Overlay, ",") != "test.php" || !m.Uncommitted {
		t.Fatalf("marker after --yes: %+v", m)
	}

	// A person declines: nothing changes.
	rt := testRuntime(t)
	rt.StdinTTY = true // line prompts: stdout is no terminal
	answer := "n"
	var asked string
	rt.YesNo = func(q string, def bool) (bool, error) { asked = q; return answer == "y", nil }
	if out, errOut, code := run(t, dir, "push"); code != exitAbort {
		t.Fatalf("declined push: code %d\n%s\n%s", code, out, errOut)
	}
	if !strings.Contains(asked, "Leave 1 file not in git on web and stop offering it?") {
		t.Errorf("question: %q", asked)
	}
	if m := marker(t, mem); strings.Join(m.Overlay, ",") != "test.php" {
		t.Fatalf("marker after a cancelled run: %+v", m)
	}

	// A person confirms without selecting it: it stays on the server and is dropped from the list.
	answer = "y"
	if out, errOut, code := run(t, dir, "push"); code != 0 || !strings.Contains(out, "deploy marker updated") {
		t.Fatalf("confirmed push: code %d\n%s\n%s", code, out, errOut)
	}
	if got := mustGet(t, mem, "/www/test.php"); got != "probe" {
		t.Errorf("test.php = %q", got)
	}
	if m := marker(t, mem); m.Uncommitted || len(m.Overlay) != 0 {
		t.Fatalf("marker after the review: %+v", m)
	}
	if out, _, _ := run(t, dir, "status"); strings.Contains(out, "uploaded uncommitted") || !strings.Contains(out, "Nothing to hoist") {
		t.Errorf("status after the review:\n%s", out)
	}

	// Rollback of that run lists it again.
	out, errOut, code = run(t, dir, "rollback", "--yes")
	if code != 0 {
		t.Fatalf("rollback: code %d\n%s\n%s", code, out, errOut)
	}
	if m := marker(t, mem); strings.Join(m.Overlay, ",") != "test.php" {
		t.Errorf("marker after rollback: %+v", m)
	}
}

func TestOverlayPushWithUncommittedKeepsTheWorkingTreeVersion(t *testing.T) {
	t.Parallel()
	dir, mem := uncommittedPush(t)
	write(t, dir, "index.php", "v4-wip")
	if out, errOut, code := run(t, dir, "push", "--yes", "-u"); code != 0 {
		t.Fatalf("push -u: code %d\n%s\n%s", code, out, errOut)
	}
	if got := mustGet(t, mem, "/www/index.php"); got != "v4-wip" {
		t.Errorf("index.php = %q", got)
	}
	m := marker(t, mem)
	if strings.Join(m.Overlay, ",") != "index.php,test.php" || m.OverlayFiles["index.php"].Size != 6 {
		t.Errorf("marker: %+v", m)
	}
}

func TestOverlayDriftAndGoneFiles(t *testing.T) {
	t.Parallel()
	dir, mem := uncommittedPush(t)
	git(t, dir, "checkout", "index.php")
	mem.Files["/www/index.php"] = []byte("edited on the server")
	out, errOut, code := run(t, dir, "push", "--yes")
	if code != exitDrift || !strings.Contains(out+errOut, "changed on the server since hoist uploaded it uncommitted") {
		t.Fatalf("drift: code %d\n%s\n%s", code, out, errOut)
	}

	// A recorded file gone from the server is not offered and drops from the list.
	mem.Files["/www/index.php"] = []byte("v3-wip")
	delete(mem.Files, "/www/test.php")
	out, errOut, code = run(t, dir, "push", "--yes")
	if code != 0 || strings.Contains(out, "not in git") {
		t.Fatalf("push: code %d\n%s\n%s", code, out, errOut)
	}
	if m := marker(t, mem); len(m.Overlay) != 0 {
		t.Errorf("marker: %+v", m)
	}
}

func TestOverlayPlanAndApply(t *testing.T) {
	t.Parallel()
	dir, mem := uncommittedPush(t)
	git(t, dir, "checkout", "index.php")
	id := savePlan(t, dir, "--delete")
	if out, errOut, code := run(t, dir, "push", "--apply", id); code != 0 {
		t.Fatalf("--apply: code %d\n%s\n%s", code, out, errOut)
	}
	if got := mustGet(t, mem, "/www/index.php"); got != "v2" {
		t.Errorf("index.php = %q", got)
	}
	if _, ok := mem.Get("/www/test.php"); !ok {
		t.Error("an applied plan deleted a file uploaded uncommitted")
	}
	if m := marker(t, mem); strings.Join(m.Overlay, ",") != "test.php" {
		t.Errorf("marker: %+v", m)
	}

	// The recorded overlay is part of the marker the plan was checked against.
	id = savePlan(t, dir)
	m := marker(t, mem)
	m.SetOverlay(nil)
	mem.Files["/www/.hoist/deployed.json"] = m.Encode()
	if _, _, code := run(t, dir, "push", "--apply", id); code != exitDrift {
		t.Errorf("--apply after the overlay changed: code %d", code)
	}
}

func TestExplicitPathRecordsUncommittedUploadInThePreviousMarker(t *testing.T) {
	t.Parallel()
	dir := project(t, "staging")
	mem := fakeServer(t, atBase())
	if _, _, code := run(t, dir, "push", "--yes", "--delete"); code != 0 {
		t.Fatal("first push failed")
	}
	before := marker(t, mem)
	write(t, dir, "probe.php", "x")
	out, errOut, code := run(t, dir, "push", "--yes", "probe.php")
	if code != 0 || !strings.Contains(out, "deploy marker updated: ") {
		t.Fatalf("push probe.php: code %d\n%s\n%s", code, out, errOut)
	}
	m := marker(t, mem)
	if m.Commit != before.Commit || !m.DeployedAt.Equal(before.DeployedAt) || strings.Join(m.Overlay, ",") != "probe.php" {
		t.Errorf("marker: %+v", m)
	}
}

// reviewer selects the overlay deletes in the review.
type reviewer struct{ app.Interactor }

func (reviewer) Review(_ context.Context, r app.Review) (app.Selection, bool, error) {
	sel := app.Selection{Files: make([]bool, len(r.Plan.Files)), Deletes: make([]bool, len(r.Plan.Deletes))}
	for i := range r.Plan.Files {
		sel.Files[i] = !r.Plan.Files[i].Off
	}
	for i, d := range r.Plan.Deletes {
		sel.Deletes[i] = d.Overlay
	}
	return sel, true, nil
}

func TestSelectedOverlayDeleteRuns(t *testing.T) {
	t.Parallel()
	dir, mem := uncommittedPush(t)
	git(t, dir, "checkout", "index.php")
	rt := *testRuntime(t)
	dir, _ = filepath.EvalSymlinks(dir) // as os.Getwd reports it
	var out bytes.Buffer
	rt.Stdout, rt.Stderr, rt.Dir = &out, &out, dir
	o, ix := presenter.New(&rt, presenter.Options{})
	a := &app.App{RT: &rt, Out: o, Ask: reviewer{ix}}
	if err := a.Push(context.Background(), app.PushOptions{}); err != nil {
		t.Fatalf("%v\n%s", err, out.String())
	}
	if _, ok := mem.Get("/www/test.php"); ok {
		t.Error("the selected delete did not run")
	}
	if got := mustGet(t, mem, "/www/index.php"); got != "v2" {
		t.Errorf("index.php = %q", got)
	}
	if m := marker(t, mem); len(m.Overlay) != 0 {
		t.Errorf("marker: %+v", m)
	}
}

func TestVerifyExpectsRecordedOverlayFiles(t *testing.T) {
	t.Parallel()
	dir, mem := uncommittedPush(t)
	git(t, dir, "checkout", "index.php")

	out, errOut, code := run(t, dir, "verify", "--extra")
	if code != 0 || !strings.Contains(out, "uploaded uncommitted, recorded  index.php") || !strings.Contains(out, "uploaded uncommitted, recorded  test.php") ||
		!strings.Contains(out, "2 uploaded uncommitted as recorded") {
		t.Fatalf("verify: code %d\n%s\n%s", code, out, errOut)
	}
	out, _, _ = run(t, dir, "verify", "--extra", "--json")
	var v struct {
		Result  string
		Overlay []struct{ Path, Status string }
	}
	if err := json.Unmarshal([]byte(out), &v); err != nil || v.Result != "match" || len(v.Overlay) != 2 || v.Overlay[0].Status != "overlay" {
		t.Fatalf("verify --json: %+v %v\n%s", v, err, out)
	}

	// Content that matches neither the commit nor the overlay stays a mismatch.
	mem.Files["/www/index.php"] = []byte("hot edit")
	if out, errOut, code := run(t, dir, "verify"); code != exitDrift || !strings.Contains(out, "different  index.php") {
		t.Fatalf("verify after a hot edit: code %d\n%s\n%s", code, out, errOut)
	}
}
