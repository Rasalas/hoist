package tui

import (
	"fmt"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
	"github.com/rasalas/hoist/internal/ui/view"
)

// shopPlan has folders in folders, a risky file and, deeper down, deletes
// that are selected only on their own row.
func shopPlan() view.Plan {
	p := view.Plan{Title: "Plan", Budget: 4}
	up := func(format string, n int) {
		for i := range n {
			p.Files = append(p.Files, view.File{Path: fmt.Sprintf(format, i), Sym: view.Modified, Size: 10})
		}
	}
	up("app/Billing/Coupons/c%d.php", 5)
	up("app/Billing/Invoices/i%d.php", 6)
	p.Files = append(p.Files, view.File{Path: "app/Billing/dump.sql", Sym: view.Added, Size: 10, Risky: "*.sql", Off: true})
	up("lang/de/l%d.php", 7)
	p.Files = append(p.Files, view.File{Path: "index.php", Sym: view.Modified, Size: 10})
	for i := range 6 {
		p.Deletes = append(p.Deletes, view.File{Path: fmt.Sprintf("docs/d%d.md", i), Sym: view.Removed, Gone: i == 5, Off: i == 5})
	}
	return p
}

// folded is a ready review of p with every folder closed, the focus in the list.
func folded(t *testing.T, in ReviewInput) *reviewModel {
	t.Helper()
	in.Target = "prod"
	m := ready(in)
	m.list.openAll(false)
	m.rebuild()
	m.focus = focusList
	return m
}

// at is the path of the row under the cursor.
func at(m *reviewModel) string {
	n, _ := m.list.current()
	if n == nil {
		return ""
	}
	return n.Path
}

func wantAt(t *testing.T, m *reviewModel, after, path string) {
	t.Helper()
	if got := at(m); got != path {
		t.Fatalf("after %s the cursor is on %q, want %q:\n%s", after, got, path, m.View())
	}
	if !m.list.visible(m.list.cursor) {
		t.Fatalf("after %s the cursor is out of view:\n%s", after, m.View())
	}
}

// shown is the row of path as drawn, "" when it is not in view.
func shown(m *reviewModel, name string) string {
	for _, l := range strings.Split(ansi.Strip(m.View()), "\n") {
		if strings.Contains(l, " "+name) {
			return l
		}
	}
	return ""
}

func TestListEntersFromTheButtonsAtTheNearestRow(t *testing.T) {
	m := ready(ReviewInput{Target: "prod", Plan: shopPlan()})
	if m.focus != focusButtons || m.button != 0 {
		t.Fatal("the review starts on the first button")
	}
	if strings.Contains(m.View(), "|> ") {
		t.Errorf("no cursor in the list while the buttons have the focus:\n%s", m.View())
	}
	send(m, "up")
	wantAt(t, m, "up", "docs/")
	send(m, "down")
	if m.focus != focusButtons {
		t.Error("down on the last row returns to the buttons")
	}
	press(m, "home")
	if m.focus != focusList || at(m) != "app/Billing/" {
		t.Errorf("home goes to the first row, not %q", at(m))
	}
}

func TestListFolderOpensInPlace(t *testing.T) {
	for _, keys := range [][2]string{{"enter", "enter"}, {"right", "left"}} {
		m := folded(t, ReviewInput{Plan: shopPlan()})
		cursorOn(t, m, "lang/de")
		before := m.list.cursor - m.list.offset
		send(m, keys[0])
		wantAt(t, m, keys[0], "lang/de/")
		if l := shown(m, "lang/de/  7 files"); !strings.Contains(l, "|> x v lang/de/") {
			t.Fatalf("an open folder keeps its row: %q", l)
		}
		if l := shown(m, "~ l3.php"); !strings.Contains(l, " x   ~ l3.php") {
			t.Fatalf("contents are indented, named relative to the folder: %q\n%s", l, m.View())
		}
		if m.list.cursor-m.list.offset != before {
			t.Error("opening moved the folder's row on screen")
		}
		if h := m.hint(200); !strings.HasPrefix(h, "enter close") {
			t.Errorf("hint %q", h)
		}
		send(m, keys[1])
		wantAt(t, m, keys[1], "lang/de/")
		if strings.Contains(m.View(), "l3.php") || !strings.Contains(shown(m, "lang/de/"), "> lang/de/") {
			t.Fatalf("%s should close it:\n%s", keys[1], m.View())
		}
		if h := m.hint(200); !strings.HasPrefix(h, "enter open") {
			t.Errorf("hint %q", h)
		}
	}
}

func TestListLeftWalksOutOfNestedFolders(t *testing.T) {
	m := folded(t, ReviewInput{Plan: shopPlan()})
	cursorOn(t, m, "app/Billing")
	send(m, "right", "down")
	wantAt(t, m, "right, down", "app/Billing/Coupons/")
	send(m, "right", "down", "down")
	wantAt(t, m, "opening the inner folder", "app/Billing/Coupons/c1.php")
	if h := m.hint(200); !strings.Contains(h, "left to Coupons/") {
		t.Errorf("the hint should name the folder: %q", h)
	}
	send(m, "right")
	wantAt(t, m, "right on a file", "app/Billing/Coupons/c1.php")
	send(m, "left")
	wantAt(t, m, "left on a file", "app/Billing/Coupons/")
	if !strings.Contains(m.View(), "c1.php") {
		t.Fatal("the first left only moves")
	}
	send(m, "left")
	wantAt(t, m, "left on the open folder", "app/Billing/Coupons/")
	if strings.Contains(m.View(), "c1.php") {
		t.Fatal("the second left closes")
	}
	send(m, "left")
	wantAt(t, m, "left on the closed folder", "app/Billing/")
	send(m, "left")
	if strings.Contains(m.View(), "Coupons/") {
		t.Fatalf("left closes the outer folder:\n%s", m.View())
	}
	send(m, "left")
	wantAt(t, m, "left on a closed top folder", "app/Billing/")
}

func TestListOpeningEverythingKeepsTheRow(t *testing.T) {
	m := folded(t, ReviewInput{Plan: shopPlan()})
	cursorOn(t, m, "lang/de")
	send(m, "v")
	wantAt(t, m, "v", "lang/de/")
	cursorOn(t, m, "app/Billing/Invoices/i2.php")
	send(m, "v")
	wantAt(t, m, "v again", "app/Billing/") // the row is hidden in there
	send(m, "v")
	wantAt(t, m, "the third v", "app/Billing/Invoices/i2.php")
}

func TestListFilterGoesBackToTheRow(t *testing.T) {
	m := folded(t, ReviewInput{Plan: shopPlan()})
	cursorOn(t, m, "lang/de")
	send(m, "/", "c", "3")
	wantAt(t, m, "a filter without the row", "app/Billing/Coupons/c3.php")
	if l := shown(m, "app/Billing/Coupons/c3.php"); l == "" {
		t.Errorf("a filtered row shows its full path:\n%s", m.View())
	}
	send(m, "esc")
	wantAt(t, m, "clearing the filter", "lang/de/")
	// A key on a filtered row makes it the chosen one.
	send(m, "/", "i", "4", "enter", "space", "esc")
	if m.on[9] {
		t.Error("space should deselect the filtered row")
	}
	wantAt(t, m, "a toggle and esc", "app/Billing/")
	send(m, "/", "z", "z")
	if at(m) != "" || !strings.Contains(m.View(), "no file matches") {
		t.Errorf("nothing matches:\n%s", m.View())
	}
	send(m, "enter", "space", "esc")
	wantAt(t, m, "an empty filter and esc", "app/Billing/")
}

func TestListKeepsTheRowWhileOthersChange(t *testing.T) {
	p := shopPlan()
	p.Files[0].Drift = "changed on the server"
	m := folded(t, ReviewInput{Plan: p, Diff: func(bool, int) string { return "--- a\n+++ b\n@@ -1 +1 @@\n-x\n+y" },
		Pull: func(i int) PullResult {
			f := p.Files[i]
			f.Drift, f.Pulled = "", true
			return PullResult{File: f}
		}})
	m.list.openAll(true)
	m.rebuild()
	cursorOn(t, m, "app/Billing/Coupons/c0.php")
	_, pull := m.Update(key("p"))
	_, diff := m.Update(key("enter"))
	send(m, "down")
	wantAt(t, m, "p and enter, then down", "app/Billing/Coupons/c1.php")
	for _, cmd := range []tea.Cmd{pull, diff} {
		drive(m, cmd)
		wantAt(t, m, "a result for another row", "app/Billing/Coupons/c1.php")
	}
	if !strings.Contains(m.View(), "+y") || !strings.Contains(m.View(), "merged with the server's change") {
		t.Fatalf("diff and merge are missing:\n%s", m.View())
	}
	for _, size := range []tea.WindowSizeMsg{{Width: 50, Height: 14}, {Width: 120, Height: 9}, {Width: 80, Height: 40}, {Width: 30, Height: 7}} {
		m.Update(size)
		wantAt(t, m, fmt.Sprintf("resizing to %dx%d", size.Width, size.Height), "app/Billing/Coupons/c1.php")
	}
}

func TestListTogglesOpenFoldersLikeClosedOnes(t *testing.T) {
	m := folded(t, ReviewInput{Plan: shopPlan(), Armed: true})
	cursorOn(t, m, "app/Billing")
	send(m, "right")
	wantSel := func(what string, n int, dump bool) {
		t.Helper()
		got := 0
		for _, on := range m.on[:12] {
			if on {
				got++
			}
		}
		if got != n || m.on[11] != dump {
			t.Fatalf("%s: %d selected, dump.sql %v; want %d, %v", what, got, m.on[11], n, dump)
		}
	}
	wantSel("at the start", 11, false)
	if l := shown(m, "app/Billing/"); !strings.Contains(l, "- v app/Billing/  11 of 12 files") {
		t.Fatalf("a partly selected open folder: %q", l)
	}
	send(m, "space")
	wantSel("space", 0, false)
	if l := shown(m, "app/Billing/"); !strings.Contains(l, ">   v app/Billing/  12 files") {
		t.Fatalf("a deselected open folder: %q", l)
	}
	send(m, "space")
	wantSel("space again", 11, false)
	cursorOn(t, m, "app/Billing/dump.sql")
	send(m, "space")
	wantSel("space on the risky row", 12, true)
	send(m, "left")
	wantAt(t, m, "left", "app/Billing/")
	send(m, "space", "space")
	wantSel("off and on through the folder", 11, false)

	cursorOn(t, m, "docs")
	send(m, "right")
	if !m.delOn[0] || m.delOn[5] {
		t.Fatalf("armed deletes: %v", m.delOn)
	}
	if h := m.hint(200); !strings.Contains(h, "space deselect all") {
		t.Errorf("a folder whose toggled rows are all on: %q", h)
	}
	send(m, "space")
	if h := m.hint(200); m.delOn[0] || !strings.Contains(h, "space select all") {
		t.Errorf("after space: %v, hint %q", m.delOn, h)
	}
	send(m, "space")
	if !m.delOn[4] || m.delOn[5] {
		t.Fatalf("a folder never selects a by-hand row, open or not: %v", m.delOn)
	}
	cursorOn(t, m, "docs/d5.md")
	send(m, "space")
	if !m.delOn[5] || m.focus != focusList {
		t.Fatal("space on the by-hand row selects it")
	}
	if l := shown(m, "docs/"); !strings.Contains(l, "docs/  6 files") {
		t.Errorf("all six: %q", l)
	}
}

func TestListStaysInSmallTerminals(t *testing.T) {
	for _, size := range [][2]int{{100, 30}, {80, 20}, {80, 12}, {60, 8}, {36, 24}, {30, 10}} {
		in := ReviewInput{Theme: plainTheme, Target: "production", Env: "LIVE", Plan: shopPlan(), Armed: true}
		in.Plan.Notes = []view.Part{view.Muted("3 include files unchanged since hoist uploaded them"), view.Muted("skipped .env (ignored)")}
		m := newReview(in, size[0], size[1])
		m.Update(readyMsg{})
		check := func(after string) {
			t.Helper()
			lines := strings.Split(m.View(), "\n")
			if len(lines) >= size[1] {
				t.Errorf("%v after %s: %d lines", size, after, len(lines))
			}
			for _, l := range lines {
				if w := ansi.StringWidth(l); w >= size[0] {
					t.Errorf("%v after %s: %d cells: %q", size, after, w, l)
				}
			}
			v := m.View()
			if !strings.HasPrefix(v, "| Plan") || !strings.Contains(v, "Cancel") || strings.TrimSpace(lines[len(lines)-1]) == "" || strings.Contains(lines[len(lines)-1], "Cancel") {
				t.Errorf("%v after %s: title, buttons and hint must stay:\n%s", size, after, v)
			}
			if m.focus == focusList && !strings.Contains(v, "\n|>") {
				t.Errorf("%v after %s: no cursor in view:\n%s", size, after, v)
			}
		}
		check("the start")
		for i, k := range strings.Fields("up v up up up home right down down left left down space v end up enter up up") {
			send(m, k)
			check(fmt.Sprintf("key %d, %s", i+1, k))
		}
	}
}

func TestReviewRecordAfterConfirmAndCancel(t *testing.T) {
	for _, last := range []string{"enter", "esc"} {
		m := ready(ReviewInput{Target: "prod", Plan: shopPlan(), Armed: true})
		m.list.openAll(false)
		m.rebuild()
		cursorOn(t, m, "lang/de")
		send(m, "right", "down", "down", "space", "left", "left")
		cursorOn(t, m, "index.php")
		send(m, "space", "/", "dump", "enter", "esc", "esc", last)
		if !m.done || m.ok != (last == "enter") {
			t.Fatalf("%s: done %v ok %v", last, m.done, m.ok)
		}
		if m.View() != "" {
			t.Errorf("the review erases itself:\n%s", m.View())
		}
		rec := m.result().Record
		for _, part := range []string{"- > app/Billing/  11 of 12 files", "    + dump.sql", "- > lang/de/  6 of 7 files", "    ~ l1.php",
			"    ~ index.php", "- > docs/  5 of 6 files", "    - d5.md"} {
			if strings.Count(rec, part) != 1 {
				t.Errorf("%s: the record should hold %q once:\n%s", last, part, rec)
			}
		}
		for _, part := range []string{"l2.php", "|>", "Cancel", "c1.php"} {
			if strings.Contains(rec, part) {
				t.Errorf("%s: the record holds %q:\n%s", last, part, rec)
			}
		}
	}
}

// A run that ends from outside leaves the record too.
func TestReviewEndMsgCancels(t *testing.T) {
	m := newReview(ReviewInput{Theme: plainTheme, Target: "prod", Plan: shopPlan()}, 80, 24)
	if _, cmd := m.Update(endMsg{}); cmd == nil || !m.done || m.ok || m.View() != "" {
		t.Errorf("done %v ok %v", m.done, m.ok)
	}
	if !strings.HasPrefix(m.result().Record, "| Plan") {
		t.Error("no record")
	}
}

func TestReviewHintsFitTheRow(t *testing.T) {
	p := shopPlan()
	p.Files[12].Drift = "changed on the server"
	in := ReviewInput{Plan: p, Diff: func(bool, int) string { return "" }, Pull: func(int) PullResult { return PullResult{} }}
	m := folded(t, in)
	m.list.openAll(true)
	m.rebuild()
	has := func(row string, want, not []string) {
		t.Helper()
		cursorOn(t, m, row)
		h := m.hint(300)
		for _, w := range want {
			if !strings.Contains(h, w) {
				t.Errorf("%s: hint %q lacks %q", row, h, w)
			}
		}
		for _, w := range not {
			if strings.Contains(h, w) {
				t.Errorf("%s: hint %q has %q", row, h, w)
			}
		}
	}
	has("lang/de", []string{"enter close", "space deselect all"}, []string{"diff", "pull", "left to"})
	has("lang/de/l0.php", []string{"enter diff", "space deselect", "p pull", "left to lang/de/"}, []string{"deselect all"})
	has("lang/de/l1.php", []string{"enter diff"}, []string{"p pull"})
	has("app/Billing/dump.sql", []string{"space select", "left to app/Billing/"}, []string{"deselect"})
	has("index.php", []string{"enter diff"}, []string{"left to"})
}

// Steps and notes are part of the card before and after the decision, and a
// run as a whole has no checkboxes.
func TestReviewWholeRunHasNoCheckboxes(t *testing.T) {
	m := ready(ReviewInput{Target: "prod", Whole: true, Diff: func(bool, int) string { return "" }, Plan: view.Plan{Title: "Release",
		Files: []view.File{{Path: "index.php", Sym: view.Modified}}, Deletes: []view.File{{Path: "old.php", Sym: view.Removed}},
		Steps: []view.Step{{Label: "Build", Items: []view.StepItem{{Name: "assets"}}}}, Notes: []view.Part{view.Muted("412 files unchanged")}}})
	press(m, "up", "space", "d", "r")
	if n, d, _ := m.counts(); n != 1 || d != 1 {
		t.Errorf("nothing toggles: %d %d", n, d)
	}
	for _, s := range []string{m.View(), m.record()} {
		for _, part := range []string{"index.php", "old.php", "Build", "assets", "412 files unchanged"} {
			if strings.Count(s, part) != 1 {
				t.Errorf("%q should be there once:\n%s", part, s)
			}
		}
		if strings.Contains(s, " x ") {
			t.Errorf("checkboxes:\n%s", s)
		}
	}
	if h := m.hint(200); strings.Contains(h, "space") || strings.Contains(h, "d deletes") {
		t.Errorf("hint %q", h)
	}
}

// hoist edit has nothing to select: the arrows scroll its diff.
func TestReviewScrollsACardWithoutRows(t *testing.T) {
	var body []string
	for i := range 60 {
		body = append(body, fmt.Sprintf("+line %02d", i))
	}
	m := ready(ReviewInput{Target: "prod", Extra: 1, Whole: true, Plan: view.Plan{Title: "Edit", Body: body}})
	send(m, "down", "down", "down")
	if v := m.View(); m.focus != focusButtons || strings.Contains(v, "line 00") || !strings.Contains(v, "line 10") {
		t.Errorf("down should scroll:\n%s", v)
	}
	send(m, "up", "up", "up")
	if !strings.Contains(m.View(), "line 00") {
		t.Errorf("up should scroll back:\n%s", m.View())
	}
	if rec := m.record(); strings.Count(rec, "+line") != 60 {
		t.Errorf("the record holds the whole diff:\n%s", rec)
	}
}
