package tui

import (
	"context"
	"fmt"
	"os/exec"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/rasalas/hoist/internal/deploy"
	"github.com/rasalas/hoist/internal/gitdiff"
	"github.com/rasalas/hoist/internal/remote"
	"github.com/rasalas/hoist/internal/ui/theme"
)

func keys(m *pushModel, ks ...string) {
	for _, k := range ks {
		var msg tea.KeyMsg
		switch k {
		case "enter":
			msg = tea.KeyMsg{Type: tea.KeyEnter}
		case "esc":
			msg = tea.KeyMsg{Type: tea.KeyEsc}
		case "tab":
			msg = tea.KeyMsg{Type: tea.KeyTab}
		case "backspace":
			msg = tea.KeyMsg{Type: tea.KeyBackspace}
		case " ":
			msg = tea.KeyMsg{Type: tea.KeySpace, Runes: []rune(" ")}
		default:
			msg = tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(k)}
		}
		m.Update(msg)
	}
}

func testReview() *Review {
	return &Review{
		RangeLabel: "a1b2c3d..HEAD",
		Uploads:    []deploy.Item{{Op: deploy.Upload, Kind: gitdiff.Modified, Rel: "a.php", Remote: "/www/a.php"}, {Op: deploy.Upload, Kind: gitdiff.Added, Rel: "b.php", Remote: "/www/b.php"}},
		Deletes:    []deploy.Item{{Op: deploy.Delete, Kind: gitdiff.Deleted, Rel: "old.php", Remote: "/www/old.php"}},
	}
}

func newTestModel(live, force bool, r *Review) *pushModel {
	never := func(context.Context, *Bridge) (remote.Client, string, error) { panic("must not connect") }
	in := PushInput{
		Theme:   theme.New(theme.Options{Plain: true}),
		Target:  TargetInfo{Live: live, EnvLabel: "LIVE", Host: "www.example.invalid", URL: "sftp://u@www.example.invalid:22/www"},
		Force:   force,
		Connect: never,
	}
	m := newPushModel(in, &Bridge{})
	m.Update(tea.WindowSizeMsg{Width: 100, Height: 30})
	m.setReview(r)
	return m
}

func testModel(live bool) *pushModel { return newTestModel(live, false, testReview()) }

func TestDeletesStayOffUntilArmed(t *testing.T) {
	m := testModel(true)
	if ups, dels := m.selection(); len(ups) != 2 || len(dels) != 0 {
		t.Fatalf("initial selection ups=%d dels=%d", len(ups), len(dels))
	}
	keys(m, "a", "a") // all/none twice: uploads back on, deletes untouched
	if _, dels := m.selection(); len(dels) != 0 {
		t.Fatal("'a' must never arm deletes")
	}
	keys(m, "d")
	if _, dels := m.selection(); len(dels) != 1 || !m.armed {
		t.Fatal("'d' should arm deletes")
	}
	keys(m, "d")
	if _, dels := m.selection(); len(dels) != 0 {
		t.Fatal("second 'd' should disarm")
	}
	keys(m, "g", " ")
	if ups, _ := m.selection(); len(ups) != 1 {
		t.Fatal("space should deselect the first upload")
	}
}

func TestLiveGateNeedsExactHost(t *testing.T) {
	m := testModel(true)
	keys(m, "enter")
	if m.phase != phaseGate {
		t.Fatalf("phase = %v", m.phase)
	}
	for _, r := range "www.example.inval" {
		keys(m, string(r))
	}
	keys(m, "enter")
	if m.phase != phaseGate {
		t.Fatal("partial host must not unlock the upload")
	}
	keys(m, "esc")
	if m.phase != phaseReview {
		t.Fatal("esc should go back to the review")
	}
	if v := m.View(); v == "" {
		t.Fatal("empty view")
	}
}

func TestStagingDockDefaultsToCancel(t *testing.T) {
	m := testModel(false)
	keys(m, "enter", "enter")
	if m.phase != phaseReview {
		t.Fatalf("enter twice must land on Cancel, phase = %v", m.phase)
	}
}

func TestDriftBlocksUntilDeselected(t *testing.T) {
	r := testReview()
	r.Drift = map[string]Drift{"/www/a.php": {Reason: "changed on the server since the base", Diff: "--- base\n+++ server\n-x\n+y\n"}}
	m := newTestModel(false, false, r)
	keys(m, "enter")
	if m.phase != phaseReview || !m.blockModal {
		t.Fatalf("drifted selection must block, phase=%v modal=%v", m.phase, m.blockModal)
	}
	if v := m.View(); !strings.Contains(v, "BLOCKED") && !strings.Contains(v, "changed on the server") {
		t.Fatalf("view should explain the block:\n%s", v)
	}
	keys(m, "esc")
	keys(m, "v")
	if !m.diffOpen {
		t.Fatal("v on a drifted row should open the diff")
	}
	keys(m, "esc", "g", " ", "enter")
	if m.phase != phaseGate {
		t.Fatalf("deselecting the drifted file should unblock, phase=%v", m.phase)
	}
}

func TestForceIgnoresDrift(t *testing.T) {
	r := testReview()
	r.Drift = map[string]Drift{"/www/a.php": {Reason: "changed on the server since the base"}}
	m := newTestModel(false, true, r)
	keys(m, "enter")
	if m.phase != phaseGate {
		t.Fatalf("--force should allow the drifted file, phase=%v", m.phase)
	}
}

func TestRollbackArmsDeletes(t *testing.T) {
	m := newTestModel(false, false, testReview())
	m.in.DeletesArmed, m.armed = true, true
	m.setReview(testReview())
	if _, dels := m.selection(); len(dels) != 1 {
		t.Fatal("rollback removes created files without arming")
	}
}

func TestIncludeFilesGetTheirOwnGroup(t *testing.T) {
	r := testReview()
	r.Uploads = append(r.Uploads, deploy.Item{Op: deploy.Upload, Kind: gitdiff.Modified, Rel: "dist/app.js", Remote: "/www/dist/app.js", Include: true})
	m := newTestModel(false, false, r)
	v := m.View()
	inc, upl := strings.Index(v, "INCLUDE FILES"), strings.Index(v, "FILES TO UPLOAD")
	if inc < 0 || upl < 0 || inc > strings.Index(v, "dist/app.js") || upl > inc {
		t.Fatalf("include group missing or out of order:\n%s", v)
	}
	if ups, _ := m.selection(); len(ups) != 3 {
		t.Errorf("include files are selected like other uploads, got %d", len(ups))
	}
}

func TestEditReviewShowsTheDiffAndReopensTheEditor(t *testing.T) {
	var diff strings.Builder
	diff.WriteString("--- a.php (server)\n+++ a.php (edited)\n@@ -1,40 +1,41 @@\n")
	for i := range 40 {
		fmt.Fprintf(&diff, " line %d\n", i)
	}
	diff.WriteString("+added at the end")
	r := &Review{Uploads: testReview().Uploads[:1], Diff: diff.String()}
	m := newTestModel(false, false, r)
	opened := 0
	m.in.Edit = func() *exec.Cmd { opened++; return exec.Command("true") }

	v := m.View()
	for _, want := range []string{"CHANGES", "+++ a.php (edited)", "e edit again"} {
		if !strings.Contains(v, want) {
			t.Errorf("view lacks %q:\n%s", want, v)
		}
	}
	if strings.Contains(v, "+added at the end") {
		t.Error("the end of a long diff should need scrolling")
	}
	keys(m, "j", "j", "j", "j", "j", "j", "j", "j", "j", "j", "j", "j", "j", "j", "j", "j", "j", "j", "j", "j", "j", "j", "j", "j", "j", "j", "j", "j", "j", "j")
	if v := m.View(); !strings.Contains(v, "+added at the end") || m.cursor != 0 {
		t.Errorf("j should scroll the diff, not move the cursor:\n%s", v)
	}
	keys(m, "e")
	if opened != 1 {
		t.Errorf("editor opened %d times", opened)
	}
}

func TestLiveGateExplainsWhyEnterDoesNothing(t *testing.T) {
	m := testModel(true)
	keys(m, "enter")
	if v := m.liveModal(); strings.Contains(v, "> w") {
		t.Errorf("placeholder fragment looks like typed input:\n%s", v)
	}
	keys(m, "enter")
	if m.phase != phaseGate || !strings.Contains(m.liveModal(), "Type the host name first") {
		t.Fatalf("empty enter: phase %v, modal:\n%s", m.phase, m.liveModal())
	}
	keys(m, "x", "enter")
	if !strings.Contains(m.liveModal(), "Host name does not match") {
		t.Fatalf("wrong host gives no hint:\n%s", m.liveModal())
	}
	keys(m, "backspace")
	if strings.Contains(m.liveModal(), "does not match") {
		t.Error("hint should clear once the user edits the input")
	}
	keys(m, "esc", "enter")
	if strings.Contains(m.liveModal(), "does not match") {
		t.Error("hint should not survive reopening the gate")
	}
}
