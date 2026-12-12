package tui

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/rasalas/hoist/internal/ui/view"
)

// The review draws the plan card itself: title, the rows with cursor and
// checkbox, what the card carries below them, then the question. Only the
// rows scroll while there is room for the rest (ADR 056).

const (
	indent = "  "
	// minRows is how many lines the rows keep before steps and notes scroll
	// along with them.
	minRows = 5
	// maxExceptions limits the rows the record adds below a closed folder.
	maxExceptions = 10
)

// frame is what one screen of the review consists of.
type frame struct {
	foot   []string // steps and notes that stay below the rows
	action []string // question, buttons and hint
	airy   bool     // blank lines below the title and above the question
	more   bool     // the rows do not fit: a line counts them
}

// cardWidth is the width of the card; one cell stays free so that no
// terminal wraps a line.
func (m *reviewModel) cardWidth() int {
	if m.width <= 0 {
		return 100
	}
	return max(12, m.width-1)
}

// inner is the width of the card's text.
func (m *reviewModel) inner() int { return m.cardWidth() - 2 }

func (m *reviewModel) checkWidth() int {
	if m.in.Whole {
		return 0
	}
	return 2
}

// plan is the card for the current selection.
func (m *reviewModel) plan() view.Plan {
	p := m.in.Plan
	if m.in.Card != nil {
		c := m.in.Card(m.on, m.delOn, m.massOK)
		p.Meta, p.Notes, p.DeleteNote = c.Meta, c.Notes, c.DeleteNote
	}
	if !m.disarmed() {
		p.DeleteNote = ""
	}
	return p
}

// disarmed reports whether deletes wait for d: there are some, none selected.
// The old name of a case-only rename goes with its upload and does not count.
func (m *reviewModel) disarmed() bool {
	some := false
	for i, on := range m.delOn {
		if !m.guarded(true, i) && m.in.Plan.Deletes[i].CaseOf == "" {
			if on {
				return false
			}
			some = true
		}
	}
	return some
}

// rebuild recomputes the card after the selection, the open folders, the
// filter, a diff or the width changed.
func (m *reviewModel) rebuild() {
	m.card = m.plan()
	rows := m.rows(false)
	m.rowCount = len(rows)
	m.list.set(rows)
	m.lay = m.columns(rows)
	m.measure()
	m.list.clamp()
}

// rows lists the card's rows with the lines that belong to them. The record
// has no filter and no diffs; below a closed folder that is partly selected
// it adds the rows that differ.
func (m *reviewModel) rows(record bool) []line {
	var out []line
	q := m.filter.Value()
	if record {
		q = ""
	}
	ups, dels := m.files()
	add := func(del bool, files []view.File) {
		items := m.list.items(del)
		if q != "" {
			items = nil
			paths := make([]string, len(files))
			for i, f := range files {
				paths[i] = f.Path
			}
			for _, n := range m.list.trees[section(del)].Filter(paths, q) {
				items = append(items, view.Item{Node: n})
			}
		}
		for _, it := range items {
			out = append(out, line{item: it, del: del})
			out = append(out, m.below(it, del, files, record)...)
			if record && it.Node.Dir && !m.list.isOpen(del, it.Node) {
				out = append(out, m.exceptions(it, del)...)
			}
		}
	}
	add(false, ups)
	n := len(out)
	add(true, dels)
	if len(out) > n {
		var sep []line
		if n > 0 {
			sep = append(sep, line{})
			if m.list.bundles(true) { // folder rows do not say that they are deletes
				sep = append(sep, line{text: m.th.Styles.Muted.Render("Deletes on the server"), pad: 1})
			}
		}
		out = append(out[:n:n], append(sep, out[n:]...)...)
		if m.card.DeleteNote != "" {
			pad := 4 + m.checkWidth()
			for _, l := range view.Lines(m.th, []view.Part{view.Muted(m.card.DeleteNote)}, m.cardWidth()-1-pad) {
				out = append(out, line{text: l, pad: pad, sub: true})
			}
		}
	}
	if len(out) == 0 && q != "" {
		out = append(out, line{text: m.th.Styles.Muted.Render("no file matches"), pad: 2 + m.checkWidth()})
	}
	return out
}

// below are the lines under a row: why it is special, and its diff.
func (m *reviewModel) below(it view.Item, del bool, files []view.File, record bool) []line {
	st, g := m.th.Styles, m.th.Glyphs
	var out []line
	pad := 4 + m.checkWidth() + 2*it.Depth
	add := func(s string) { out = append(out, line{text: s, pad: pad, del: del, sub: true}) }
	r := view.ListRow(m.th, files, it, m.list.isOpen(del, it.Node))
	if r.Conflict != "" {
		add(st.Fail.Render(g.Warn + " " + r.Conflict))
	}
	if r.Drift != "" {
		add(st.Fail.Render(g.Warn + " " + r.Drift))
	}
	if r.Risky != "" {
		add(st.Warn.Render(g.Warn + " " + r.Risky))
	}
	if r.Hint != "" {
		add(st.Muted.Render(r.Hint))
	}
	if it.Node.Dir {
		return out
	}
	i := it.Node.Index
	switch {
	case del:
	case m.pulling[i]:
		add(st.Muted.Render("merging with the server" + g.Ellipsis))
	case m.pullErr[i] != "":
		add(st.Warn.Render(g.Warn + " " + m.pullErr[i]))
	case files[i].Pulled && files[i].Conflict == 0 && m.in.Pull != nil && !record:
		add(st.Muted.Render(view.PulledHint))
	}
	if k := (rowKey{del, i}); m.open[k] && !record {
		d, ok := m.diffs[k]
		switch {
		case !ok:
			add(st.Muted.Render("loading diff" + g.Ellipsis))
		case d == "":
			add(st.Muted.Render("no text diff (binary, include file or unchanged)"))
		default:
			for _, l := range view.DiffLines(m.th, d, m.cardWidth()-1-pad, 400) {
				add(l)
			}
		}
	}
	return out
}

// exceptions lists what is left out of a closed folder in the record, or
// what is selected when that is less.
func (m *reviewModel) exceptions(it view.Item, del bool) []line {
	n, off := len(it.Node.Files), 0
	sel := m.selected(del)
	for _, i := range it.Node.Files {
		if !sel[i] {
			off++
		}
	}
	if off == 0 || off == n {
		return nil
	}
	state := off > n-off // the state of the rows that are fewer
	var out []line
	var walk func(n *view.Node)
	walk = func(n *view.Node) {
		for _, k := range n.Kids {
			c := 0
			for _, i := range filesOf(k) {
				if sel[i] == state {
					c++
				}
			}
			switch {
			case c == 0:
			case c == len(filesOf(k)) && (!k.Dir || k.Bundles()):
				out = append(out, line{item: view.Item{Node: k, Depth: it.Depth + 1, Base: it.Node.Path}, del: del})
			default:
				walk(k)
			}
		}
	}
	walk(it.Node)
	if rest := len(out) - maxExceptions; rest > 1 {
		out = append(out[:maxExceptions:maxExceptions], line{pad: 6 + m.checkWidth() + 2*it.Depth, del: del,
			text: m.th.Styles.Muted.Render(fmt.Sprintf("%s %d more", m.th.Glyphs.Ellipsis, rest))})
	}
	return out
}

func filesOf(n *view.Node) []int {
	if n.Dir {
		return n.Files
	}
	return []int{n.Index}
}

func (m *reviewModel) selected(del bool) []bool {
	if del {
		return m.delOn
	}
	return m.on
}

// columns fixes the column widths so that toggling never moves them: every
// row as if selected, folders with room for "16 of 17 files".
func (m *reviewModel) columns(lines []line) view.Layout {
	ups, dels := m.files()
	for _, files := range [][]view.File{ups, dels} {
		for i := range files {
			files[i].Off = false
		}
	}
	var rows []view.Row
	for _, l := range lines {
		if l.item.Node == nil {
			continue
		}
		r := view.ListRow(m.th, pick(l.del, ups, dels), l.item, false)
		if r.Dir && !m.in.Whole {
			r.NameW += len(strconv.Itoa(len(l.item.Node.Files))) + len(" of ")
		}
		rows = append(rows, r)
	}
	return view.Columns(rows, m.cardWidth()-3-m.checkWidth())
}

func pick(del bool, ups, dels []view.File) []view.File {
	if del {
		return dels
	}
	return ups
}

// extra are the release steps and notes below the rows, each with a blank
// line above; a card without rows needs none above the first.
func (m *reviewModel) extra() []string {
	var out []string
	if len(m.card.Steps) > 0 {
		out = append(append(out, ""), view.StepLines(m.th, m.card.Steps, m.inner())...)
	}
	if len(m.card.Notes) > 0 {
		out = append(append(out, ""), view.Lines(m.th, m.card.Notes, m.inner())...)
	}
	if len(out) > 0 && !m.hasRows() {
		out = out[1:]
	}
	return out
}

func (m *reviewModel) hasRows() bool { return len(m.in.Plan.Files)+len(m.in.Plan.Deletes) > 0 }

// body is the diff of hoist edit.
func (m *reviewModel) body() []string {
	if len(m.card.Body) == 0 {
		return nil
	}
	var out []string
	if m.hasRows() || len(m.card.Steps)+len(m.card.Notes) > 0 {
		out = append(out, "")
	}
	for _, l := range m.card.Body {
		out = append(out, view.Fit(m.th, l, m.inner()))
	}
	return out
}

func textLines(text []string) []line {
	out := make([]line, len(text))
	for i, t := range text {
		out[i] = line{text: t, pad: 1}
	}
	return out
}

// measure splits the terminal between the rows and everything else. The
// question, buttons and hint always stay; steps and notes scroll with the
// rows only when the terminal is too short for both.
func (m *reviewModel) measure() {
	height := m.height
	if height <= 0 {
		height = 24
	}
	height-- // the frame never fills the screen, so drawing it cannot scroll
	extra, body, action := m.extra(), m.body(), m.action()
	rows := m.list.lines[:m.rowCount:m.rowCount]
	all := append(append(rows, textLines(extra)...), textLines(body)...)
	filter := 0
	if m.filterShown() {
		filter = 1
	}
	try := func(lines []line, foot []string, airy bool, least int) bool {
		room := height - 1 - len(foot) - len(action) - filter
		if airy {
			room -= 2 - filter // the filter takes the blank line below the title
		}
		f := frame{foot: foot, action: action, airy: airy, more: room < len(lines)}
		if f.more {
			room--
		} else {
			room = len(lines)
		}
		if f.more && room < least {
			return false
		}
		m.list.lines, m.list.room, m.frame = lines, max(1, room), f
		return true
	}
	switch {
	case len(body) == 0 && try(rows, extra, true, minRows):
	case try(all, nil, true, minRows-1):
	default:
		try(all, nil, false, 0)
	}
	m.list.clamp()
}

func (m *reviewModel) filterShown() bool { return m.focus == focusFilter || m.filter.Value() != "" }

func (m *reviewModel) View() string {
	if m.done {
		return "" // the record takes its place
	}
	bar := view.Bar(m.th.Styles.CardPlan)
	l, f := &m.list, m.frame
	out := []string{bar + " " + view.PlanTitle(m.th, m.card, m.inner())}
	if m.filterShown() {
		out = append(out, view.Fit(m.th, bar+" "+m.filter.View(), m.cardWidth()))
	} else if f.airy && len(l.lines)+len(f.foot) > 0 {
		out = append(out, barLine(bar, m.above()))
	}
	ups, dels := m.files()
	end := min(len(l.lines), l.offset+l.room)
	for i := l.offset; i < end; i++ {
		out = append(out, bar+m.render(l.lines[i], m.lay, ups, dels, i == l.cursor && m.focus != focusButtons))
	}
	if f.more {
		dash := "–"
		if m.th.ASCII {
			dash = "-"
		}
		out = append(out, bar+" "+m.th.Styles.Subtle.Render(fmt.Sprintf("%d%s%d of %d lines", l.offset+1, dash, end, len(l.lines))))
	}
	for _, t := range f.foot {
		out = append(out, barLine(bar, t))
	}
	if f.airy {
		out = append(out, "")
	}
	return strings.Join(append(out, f.action...), "\n")
}

// above names the folder of the first row in view when its own row is
// scrolled away.
func (m *reviewModel) above() string {
	i := m.list.next(m.list.offset-1, 1)
	if i < 0 || m.list.offset == 0 {
		return ""
	}
	p := m.list.lines[i].item.Node.Folder()
	if p == nil || m.list.flat {
		return ""
	}
	return strings.Repeat(" ", 1+m.checkWidth()) + view.Fit(m.th, m.th.Styles.Muted.Render(m.th.Glyphs.FolderOpen+" "+p.Path), m.inner()-1-m.checkWidth())
}

func barLine(bar, text string) string {
	if text == "" {
		return bar
	}
	return bar + " " + text
}

// record is the card that stays in the scrollback: the rows as they were
// shown, with the final selection.
func (m *reviewModel) record() string {
	m.card = m.plan()
	bar := view.Bar(m.th.Styles.CardPlan)
	ups, dels := m.files()
	lines := m.rows(true)
	lay := m.columns(lines)
	out := []string{bar + " " + view.PlanTitle(m.th, m.card, m.inner())}
	all := append(append(lines, textLines(m.extra())...), textLines(m.body())...)
	if len(all) > 0 {
		out = append(out, bar)
	}
	for _, l := range all {
		out = append(out, bar+m.render(l, lay, ups, dels, false))
	}
	return strings.Join(out, "\n")
}

// render draws one line of the card after its bar.
func (m *reviewModel) render(l line, lay view.Layout, ups, dels []view.File, focus bool) string {
	th, w := m.th, m.cardWidth()-1
	if l.item.Node == nil {
		if l.text == "" {
			return ""
		}
		return view.Fit(th, strings.Repeat(" ", l.pad)+l.text, w)
	}
	cursor := " "
	if focus {
		cursor = th.Styles.Cursor.Render(th.Glyphs.Cursor)
	}
	s := cursor + " "
	if !m.in.Whole {
		s += m.check(l) + " "
	}
	open := m.list.isOpen(l.del, l.item.Node)
	s = view.Fit(th, s+lay.Render(th, view.ListRow(th, pick(l.del, ups, dels), l.item, open), focus), w)
	if focus {
		s = th.Highlight(s, min(w, 4+m.checkWidth()+lay.Width()))
	}
	return s
}

// check is the checkbox of a row: on, off or partly on (folders).
func (m *reviewModel) check(l line) string {
	st, g := m.th.Styles, m.th.Glyphs
	sel, idx, n := m.selected(l.del), filesOf(l.item.Node), 0
	for _, i := range idx {
		if sel[i] {
			n++
		}
	}
	switch n {
	case len(idx):
		return st.OK.Render(g.Checked)
	case 0:
		return st.Subtle.Render(g.Unchecked)
	}
	return st.Warn.Render(g.Partial)
}

// action is the question, the buttons and the hint below the card.
func (m *reviewModel) action() []string {
	th, w := m.th, m.cardWidth()-2
	var out []string
	q, meta := m.question()
	if b := m.blocked(); b != "" && b != nothingSelected {
		out = view.Parts(th, []view.Part{view.Warn(th, q), view.Muted(meta)}, w)
	} else {
		out = view.Question(th, q, meta, w)
	}
	focus := m.button
	if m.focus != focusButtons {
		focus = -1
	}
	out = append(out, view.Fit(th, view.Buttons(th, m.buttons(), focus), w), m.hint(w))
	for i := range out {
		out[i] = indent + out[i]
	}
	return out
}

// hint names the keys for what has the focus; the ones for the row or
// button come first, as a narrow terminal cuts the rest.
func (m *reviewModel) hint(w int) string {
	g := m.th.Glyphs
	lr, left := "←→", "←"
	if m.th.ASCII {
		lr, left = "left/right", "left"
	}
	var pairs []string
	add := func(show bool, key, what string) {
		if show {
			pairs = append(pairs, key, what)
		}
	}
	mass := m.massDelete() != ""
	arm := !m.in.Whole && len(m.delOn) > 0
	risky := !m.in.Whole && m.risky() > 0
	fold, folds := m.list.foldable(), "open all"
	if fold && m.list.allOpen() {
		folds = "close all"
	}
	switch m.focus {
	case focusFilter:
		add(true, "enter", "keep filter")
		add(true, "esc", "clear")
	case focusList:
		n, del := m.list.current()
		if n != nil {
			open := m.open[rowKey{del, n.Index}] && !n.Dir
			switch {
			case n.Dir && m.list.isOpen(del, n):
				add(true, "enter", "close")
			case n.Dir:
				add(true, "enter", "open")
			default:
				add(m.in.Diff != nil, "enter", "diff")
			}
			_, idx, on := m.selection()
			what := "select"
			if on {
				what = "deselect"
			}
			if n.Dir {
				what += " all"
			}
			add(len(idx) > 0, "space", what)
			add(m.pullable(), "p", "pull")
			if p := m.list.parent(); p >= 0 && (!n.Dir || !m.list.isOpen(del, n)) {
				add(true, left, "to "+m.list.lines[p].item.Name())
			}
			switch {
			case open:
				add(true, "esc", "close diff")
			case m.filter.Value() != "":
				add(true, "esc", "clear filter")
			default:
				add(true, "esc", "buttons")
			}
		} else {
			add(true, "esc", "clear filter")
		}
		add(mass, "m", "many deletes")
		add(true, "/", "filter")
		add(risky, "r", "risky")
		add(arm, "d", "deletes")
		add(fold, "v", folds)
	default:
		add(true, "enter", strings.ToLower(m.buttons()[m.button].Label))
		add(m.in.AltKey != "", m.in.AltKey, strings.ToLower(m.in.Alt))
		add(mass, "m", "many deletes")
		add(true, lr, "buttons")
		add(m.browsable(), g.Up, "files")
		add(!m.browsable() && m.frame.more, g.Up+g.Down, "scroll")
		add(true, "esc", "cancel")
		add(m.browsable() && m.frame.more, "pgdn", "scroll")
		add(risky, "r", "risky")
		add(arm, "d", "deletes")
		add(m.in.Leftovers > 0, "x", "leftovers")
		add(fold, "v", folds)
	}
	return view.Hint(m.th, w, pairs...)
}
