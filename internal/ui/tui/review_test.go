package tui

import (
	"fmt"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
	"github.com/rasalas/hoist/internal/ui/theme"
	"github.com/rasalas/hoist/internal/ui/view"
)

var plainTheme = theme.New(theme.Options{Plain: true})

func key(s string) tea.KeyMsg {
	switch s {
	case "enter":
		return tea.KeyMsg{Type: tea.KeyEnter}
	case "esc":
		return tea.KeyMsg{Type: tea.KeyEsc}
	case "up":
		return tea.KeyMsg{Type: tea.KeyUp}
	case "down":
		return tea.KeyMsg{Type: tea.KeyDown}
	case "right":
		return tea.KeyMsg{Type: tea.KeyRight}
	case "left":
		return tea.KeyMsg{Type: tea.KeyLeft}
	case "space":
		return tea.KeyMsg{Type: tea.KeySpace, Runes: []rune{' '}}
	case "ctrl+c":
		return tea.KeyMsg{Type: tea.KeyCtrlC}
	case "backspace":
		return tea.KeyMsg{Type: tea.KeyBackspace}
	}
	return tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(s)}
}

func send(m tea.Model, keys ...string) tea.Model {
	for _, k := range keys {
		m, _ = m.Update(key(k))
	}
	return m
}

func sample(n int) view.Plan {
	p := view.Plan{Title: "Plan"}
	p.Files = append(p.Files, view.File{Path: "index.php", Sym: view.Modified, Add: 2, Del: 1, Lines: true, Size: 10})
	for i := 0; i < n; i++ {
		p.Files = append(p.Files, view.File{Path: fmt.Sprintf("vendor/lib/F%02d.php", i), Sym: view.Added, Size: 5, Include: true})
	}
	p.Deletes = []view.File{{Path: "old.php", Sym: view.Removed, Del: 3, Lines: true}}
	return p
}

func ready(in ReviewInput) *reviewModel {
	if in.Theme.Glyphs.Cursor == "" {
		in.Theme = plainTheme
	}
	m := newReview(in, 80, 30)
	m.Update(readyMsg{})
	return m
}

func TestReviewDiscardsKeysTypedBeforeTheQuestion(t *testing.T) {
	m := newReview(ReviewInput{Theme: plainTheme, Target: "prod", Plan: sample(2)}, 80, 30)
	send(m, "enter", "y")
	if m.done {
		t.Fatal("a key typed before the question was shown confirmed it")
	}
	m.Update(readyMsg{})
	send(m, "enter")
	if !m.done || !m.ok {
		t.Fatal("enter after the question should upload")
	}
}

func TestReviewStartsOnUploadAndCtrlCAborts(t *testing.T) {
	m := ready(ReviewInput{Target: "prod", Plan: sample(2)})
	if !strings.Contains(m.View(), "> Upload") {
		t.Errorf("focus should start on Upload:\n%s", m.View())
	}
	m = newReview(ReviewInput{Theme: plainTheme, Target: "prod", Plan: sample(2)}, 80, 30)
	send(m, "ctrl+c")
	if !m.done || m.ok {
		t.Error("ctrl+c must abort, even before the question is armed")
	}
	m = ready(ReviewInput{Target: "prod", Plan: sample(2)})
	send(m, "esc")
	if !m.done || m.ok {
		t.Error("esc cancels")
	}
}

func TestReviewListTogglesFoldersAndArmsDeletes(t *testing.T) {
	m := ready(ReviewInput{Target: "prod", Plan: sample(40)})
	if !strings.Contains(m.View(), "vendor/lib/  40 files") {
		t.Fatalf("the plan is the list from the start:\n%s", m.View())
	}
	cursorOn(t, m, "vendor/lib")
	send(m, "space")
	if n, _, _ := m.counts(); n != 1 {
		t.Errorf("space on the folder should deselect its 40 files, %d left", n)
	}
	send(m, "d")
	if _, d, _ := m.counts(); d != 1 {
		t.Error("d arms the deletes")
	}
	q, _ := m.question()
	if q != "Upload 1 file and delete 1 to prod?" {
		t.Errorf("question %q", q)
	}
	send(m, "esc")
	if m.focus != focusButtons || m.button != 0 {
		t.Error("esc returns to the buttons with Upload focused")
	}
	send(m, "enter")
	r := m.result()
	if !m.ok || r.Files[1] || !r.Files[0] || !r.Deletes[0] {
		t.Errorf("result %+v", r)
	}
}

func TestReviewFilterAndDiff(t *testing.T) {
	m := ready(ReviewInput{Target: "prod", Plan: sample(40), Diff: func(del bool, i int) string {
		return "--- a\n+++ b\n@@ -1 +1 @@\n-old line\n+new line\n"
	}})
	send(m, "up", "/", "F1", "7")
	v := m.View()
	if !strings.Contains(v, "F17.php") || strings.Contains(v, "F18.php") || strings.Contains(v, "index.php") {
		t.Fatalf("filter:\n%s", v)
	}
	press(m, "enter", "enter")
	if !strings.Contains(m.View(), "+new line") {
		t.Errorf("enter should expand the diff:\n%s", m.View())
	}
	send(m, "esc")
	if strings.Contains(m.View(), "+new line") {
		t.Error("esc collapses the diff first")
	}
}

func TestReviewDriftBlocksUploadUntilDeselected(t *testing.T) {
	p := sample(0)
	p.Files[0].Drift = "changed on the server"
	p.Files = append(p.Files, view.File{Path: "b.php", Sym: view.Added, Size: 1})
	m := ready(ReviewInput{Target: "prod", Plan: p})
	if m.button != 1 || !strings.Contains(m.View(), "1 selected file changed on the server") {
		t.Fatalf("drift should disable Upload:\n%s", m.View())
	}
	send(m, "y")
	if m.done {
		t.Fatal("y must not upload drifted files")
	}
	cursorOn(t, m, "index.php")
	send(m, "space", "esc", "enter")
	if !m.ok || m.result().Files[0] {
		t.Errorf("deselecting the drifted file re-enables Upload: ok=%v %+v", m.ok, m.result())
	}
	m = ready(ReviewInput{Target: "prod", Plan: p, Force: true})
	if m.button != 0 {
		t.Error("--force keeps Upload enabled")
	}
}

func TestReviewAltButton(t *testing.T) {
	m := ready(ReviewInput{Target: "prod", Plan: sample(1), Alt: "Edit again", AltKey: "e"})
	send(m, "e")
	if !m.ok || !m.result().Alt {
		t.Error("e chooses the alt button")
	}
}

func TestReviewLinesFitTheWidth(t *testing.T) {
	for _, w := range []int{40, 80, 120} {
		m := newReview(ReviewInput{Theme: plainTheme, Target: "a-target-with-a-long-name", Env: "LIVE", Plan: sample(60), Leftovers: 2}, w, 30)
		m.Update(readyMsg{})
		for _, v := range []string{m.View(), send(m, "up", "right").View()} {
			for _, l := range strings.Split(v, "\n") {
				if ansi.StringWidth(l) > w {
					t.Errorf("width %d: line too wide (%d): %q", w, ansi.StringWidth(l), l)
				}
			}
		}
	}
}

// cursorOn focuses the list row of path (a folder without a trailing slash).
func cursorOn(t *testing.T, m *reviewModel, path string) {
	t.Helper()
	m.focus = focusList
	for i, l := range m.list.lines {
		if l.item.Node != nil && strings.TrimSuffix(l.item.Node.Path, "/") == path {
			m.list.moveTo(i)
			return
		}
	}
	t.Fatalf("no row %s:\n%s", path, m.View())
}

func riskyPlan() view.Plan {
	p := view.Plan{Title: "Plan", Budget: 3} // small enough to group the folders
	p.Files = []view.File{
		{Path: "db/dump.sql", Sym: view.Added, Size: 9, Risky: "*.sql", Off: true},
		{Path: "db/seed.php", Sym: view.Added, Size: 5},
		{Path: "index.php", Sym: view.Modified, Size: 10},
		{Path: "logs/a.log", Sym: view.Added, Size: 3, Risky: "*.log", Off: true},
		{Path: "logs/b.log", Sym: view.Added, Size: 3, Risky: "*.log", Off: true},
	}
	return p
}

func TestReviewFoldersNeverSelectRiskyFiles(t *testing.T) {
	m := ready(ReviewInput{Target: "prod", Plan: riskyPlan()})
	sel := func() []bool { return m.result().Files }
	cursorOn(t, m, "db")
	send(m, "space")
	if s := sel(); s[0] || s[1] {
		t.Fatalf("space on db/ deselects seed.php and leaves dump.sql off: %v", s)
	}
	send(m, "space")
	if s := sel(); s[0] || !s[1] {
		t.Fatalf("space on db/ again selects seed.php only: %v", s)
	}
	cursorOn(t, m, "logs")
	send(m, "space")
	if s := sel(); s[3] || s[4] {
		t.Fatalf("a folder of risky files is not selected by space: %v", s)
	}
	send(m, "r")
	if s := sel(); !s[0] || !s[3] || !s[4] {
		t.Fatalf("r selects every risky file: %v", s)
	}
	cursorOn(t, m, "db")
	send(m, "space", "space")
	if s := sel(); s[0] || !s[1] {
		t.Fatalf("deselecting and selecting db/ drops the opt-in for dump.sql: %v", s)
	}
	send(m, "right")
	cursorOn(t, m, "db/dump.sql")
	send(m, "space")
	if s := sel(); !s[0] {
		t.Fatalf("space on the risky row itself selects it: %v", s)
	}
}

func TestReviewFoldersSelectRiskyFilesThatStartSelected(t *testing.T) {
	p := riskyPlan()
	for i := range p.Files {
		p.Files[i].Off = false // staging, or --allow-risky
	}
	m := ready(ReviewInput{Target: "stage", Plan: p})
	cursorOn(t, m, "logs")
	send(m, "space", "space")
	if s := m.result().Files; !s[3] || !s[4] {
		t.Fatalf("risky files that start selected toggle with their folder: %v", s)
	}
}

func TestReviewRTogglesRiskyFiles(t *testing.T) {
	p := sample(0)
	p.Files = append(p.Files, view.File{Path: "dump.sql", Sym: view.Added, Size: 9, Risky: "*.sql", Off: true})
	m := ready(ReviewInput{Target: "prod", Plan: p})
	if m.result().Files[1] || !strings.Contains(m.View(), "r risky") {
		t.Fatalf("risky file should start off with an r hint:\n%s", m.View())
	}
	send(m, "r")
	if !m.result().Files[1] {
		t.Fatal("r selects the risky file")
	}
	send(m, "r")
	if m.result().Files[1] || !m.result().Files[0] {
		t.Errorf("r again deselects only risky files: %+v", m.result().Files)
	}
}

func TestReviewOverlayDeletesAreSelectedOnlyOnTheirOwnRow(t *testing.T) {
	p := view.Plan{Files: []view.File{{Path: "index.php", Sym: view.Modified, Size: 2}},
		Deletes: []view.File{{Path: "old.php", Sym: view.Removed}}, Budget: 3}
	for _, n := range []string{"a", "b", "c", "d", "e"} {
		p.Deletes = append(p.Deletes, view.File{Path: "stray/" + n + ".php", Sym: view.Removed, Overlay: true, Off: true})
	}
	p.Deletes[5].Overlay, p.Deletes[5].Gone = false, true // an ignored copy no longer in git (ADR 055) is as careful
	m := ready(ReviewInput{Target: "prod", Plan: p, Armed: true, Extra: 1,
		Ask: func(n, d int, _ int64) string { return fmt.Sprintf("%d/%d", n, d) }})
	on := func() int {
		n := 0
		for _, v := range m.result().Deletes[1:] {
			if v {
				n++
			}
		}
		return n
	}
	if !m.result().Deletes[0] || on() != 0 {
		t.Fatalf("armed: only old.php starts selected: %v", m.result().Deletes)
	}
	send(m, "d")
	if m.result().Deletes[0] || on() != 0 {
		t.Fatalf("d disarms old.php and leaves the rest: %v", m.result().Deletes)
	}
	send(m, "d")
	if !m.result().Deletes[0] || on() != 0 {
		t.Fatalf("d arms old.php only: %v", m.result().Deletes)
	}
	cursorOn(t, m, "stray")
	send(m, "space")
	if on() != 0 {
		t.Fatalf("a folder does not select files uploaded uncommitted: %v", m.result().Deletes)
	}
	send(m, "right")
	cursorOn(t, m, "stray/c.php")
	send(m, "space")
	if !m.result().Deletes[3] || on() != 1 {
		t.Fatalf("space on the row selects it: %v", m.result().Deletes)
	}
	if !strings.Contains(m.View(), view.File{Sym: view.Removed, Overlay: true}.ByHandHint()) {
		t.Errorf("the hint is missing:\n%s", m.View())
	}
	// Nothing selected still confirms: leaving them is a choice (Extra).
	send(m, "space")
	cursorOn(t, m, "old.php")
	send(m, "space")
	cursorOn(t, m, "index.php")
	send(m, "space")
	if q, _ := m.question(); q != "0/0" || m.blocked() != "" {
		t.Errorf("question %q, blocked %q", q, m.blocked())
	}
}

func TestReviewPMergesADriftedRow(t *testing.T) {
	p := sample(0)
	p.Files[0].Drift = "changed on the server"
	calls := 0
	pull := func(i int) PullResult {
		calls++
		f := p.Files[i]
		f.Drift, f.Pulled, f.Add = "", true, 3
		return PullResult{File: f}
	}
	m := ready(ReviewInput{Target: "prod", Plan: p, Pull: pull, Diff: func(bool, int) string { return "--- a\n+++ b\n@@ -1 +1 @@\n-x\n+y" }})
	if q, meta := m.question(); !strings.Contains(q, "changed on the server") || !strings.Contains(meta, "p on a row") {
		t.Fatalf("blocked question %q %q", q, meta)
	}
	cursorOn(t, m, "index.php")
	if !strings.Contains(m.hint(200), "p pull") {
		t.Errorf("hint lacks p: %s", m.hint(200))
	}
	press(m, "p")
	if calls != 1 || m.blocked() != "" || !strings.Contains(m.View(), view.PulledHint) || !strings.Contains(m.View(), "(merged with the server)") {
		t.Fatalf("after p: calls %d blocked %q\n%s", calls, m.blocked(), m.View())
	}
	press(m, "p")
	if calls != 1 {
		t.Error("p on a row without drift does nothing")
	}
	press(m, "esc", "enter")
	if !m.ok || !m.result().Files[0] {
		t.Errorf("the merged row uploads: %+v", m.result())
	}
}

func TestReviewPConflictEndsTheReview(t *testing.T) {
	p := sample(0)
	p.Files[0].Drift = "changed on the server"
	m := ready(ReviewInput{Target: "prod", Plan: p, Pull: func(int) PullResult { return PullResult{Conflict: true} }})
	cursorOn(t, m, "index.php")
	press(m, "p")
	if !m.done || !m.conflict || m.ok {
		t.Fatalf("done %v conflict %v ok %v", m.done, m.conflict, m.ok)
	}
	m = ready(ReviewInput{Target: "prod", Plan: p, Pull: func(int) PullResult { return PullResult{Err: "not merged: binary"} }})
	cursorOn(t, m, "index.php")
	press(m, "p")
	if m.done || !strings.Contains(m.View(), "not merged: binary") || m.blocked() == "" {
		t.Errorf("an unmerged file keeps blocking:\n%s", m.View())
	}
	m = ready(ReviewInput{Target: "prod", Plan: p})
	cursorOn(t, m, "index.php")
	press(m, "p")
	if strings.Contains(m.hint(200), "p pull") || m.done {
		t.Error("without Pull there is no p")
	}
}

// An unresolved file holds the button, --force or not; without it the rest goes.
func TestReviewStopsAtConflictMarkers(t *testing.T) {
	in := ReviewInput{Target: "prod", Force: true, Plan: view.Plan{Title: "Plan", Files: []view.File{
		{Path: "coupons.php", Sym: view.Modified, Size: 10, Pulled: true, Conflict: 4},
		{Path: "index.php", Sym: view.Modified, Size: 10},
	}}}
	m := ready(in)
	frame := ansi.Strip(m.View())
	if !strings.Contains(frame, "unresolved conflict markers, line 4") || strings.Contains(frame, "merged with the server") ||
		!strings.Contains(frame, "1 selected file has unresolved conflict markers") {
		t.Fatalf("frame:\n%s", frame)
	}
	send(m, "left", "enter")
	if m.done && m.ok {
		t.Fatal("a file with conflict markers was confirmed")
	}
	m = ready(in)
	send(m, "home", "space")
	if b := m.blocked(); b != "" {
		t.Errorf("blocked after deselecting the file: %s", b)
	}
	in.AllowConflicts = true
	m = ready(in)
	send(m, "enter")
	if !m.done || !m.ok {
		t.Error("--allow-conflict-markers should let the file through")
	}
}

// A resolved pulled file reads as merged and needs no further step.
func TestReviewOfAResolvedFile(t *testing.T) {
	m := ready(ReviewInput{Target: "prod", Plan: view.Plan{Title: "Plan", Files: []view.File{{Path: "coupons.php", Sym: view.Modified, Size: 10, Pulled: true}}},
		Pull: func(int) PullResult { return PullResult{} }})
	// Only p in the review has a diff of what came from the server.
	if f := ansi.Strip(m.View()); !strings.Contains(f, "(merged with the server)") || strings.Contains(f, view.PulledHint) {
		t.Errorf("frame:\n%s", f)
	}
	send(m, "enter")
	if !m.done || !m.ok {
		t.Error("enter should upload")
	}
}

// hoist edit: enter does not upload, e goes back to the editor.
func TestReviewOfAnEditWithConflictMarkers(t *testing.T) {
	in := ReviewInput{Target: "prod", Whole: true, Alt: "Edit again", AltKey: "e", Plan: view.Plan{Title: "Edit", Files: []view.File{{Path: "coupons.php", Sym: view.Modified, Conflict: 2}}}}
	m := ready(in)
	if f := ansi.Strip(m.View()); !strings.Contains(f, "e opens the editor again") {
		t.Errorf("frame:\n%s", f)
	}
	send(m, "enter")
	if m.done && m.ok && !m.alt {
		t.Error("enter uploaded a file with conflict markers")
	}
	m = ready(in)
	send(m, "e")
	if !m.done || !m.alt {
		t.Error("e should open the editor again")
	}
}
