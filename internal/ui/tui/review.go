package tui

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/rasalas/hoist/internal/ui/format"
	"github.com/rasalas/hoist/internal/ui/theme"
	"github.com/rasalas/hoist/internal/ui/view"
)

// ErrCancelled means the user cancelled a question (esc, n or ctrl+c).
var ErrCancelled = errors.New("cancelled by user")

// ReviewInput is the confirmation below a printed plan.
type ReviewInput struct {
	Theme  theme.Theme
	Verb   string // the primary button, e.g. "Upload"
	Target string // target name for the question
	Env    string // LIVE, STAGING, DEV
	Plan   view.Plan
	Armed  bool // deletes start selected
	Force  bool // files changed on the server do not block
	// Leftovers is the number of temp files of an interrupted run; x removes them first.
	Leftovers int
	Clean     bool
	// Diff returns the unified diff of an upload (del false) or delete; it runs off the UI goroutine.
	Diff func(del bool, i int) string
	// Ask phrases the question for a selection; nil uses "Upload 6 files to NAME?".
	Ask func(files, deletes int, size int64) string
	// Extra counts changes that are not rows (folders to remove), so an empty selection can still run.
	Extra int
	// Alt is an optional second button (e.g. "Edit again") chosen with AltKey.
	Alt    string
	AltKey string
	// Whole runs every row as one release: nothing toggles, the list only browses.
	Whole bool
	// Pull merges the server's change into upload i's local file (p on a
	// drifted row); nil hides the key. It runs off the UI goroutine.
	Pull func(i int) PullResult
	// MassDelete names unusually many deletes in a selection, "" when there
	// are not; m confirms them (ADR 047). nil turns the check off.
	MassDelete func(deletes []bool) string
}

// PullResult is what p did to a row.
type PullResult struct {
	File     view.File // the row after a clean merge
	Conflict bool      // conflict markers written: the review ends
	Err      string    // nothing merged, shown below the row
}

// ReviewResult is the confirmed selection.
type ReviewResult struct {
	Files   []bool // per upload: selected
	Deletes []bool
	Clean   bool
	Alt     bool // the Alt button was chosen
	// Conflict is set when p left conflict markers in a file; nothing runs.
	Conflict bool
	// AllowMassDelete: m confirmed unusually many deletes.
	AllowMassDelete bool
}

// armDelay is how long keys are ignored after the question appears.
var armDelay = 150 * time.Millisecond

type readyMsg struct{}

type diffMsg struct {
	key  rowKey
	text string
}

type pullMsg struct {
	i   int
	res PullResult
}

type rowKey struct {
	del bool
	i   int
}

type focusArea int

const (
	focusButtons focusArea = iota
	focusList
	focusFilter
)

// line is one line of the list: a file or folder row, or a line below it.
type line struct {
	node *view.Node
	del  bool
	text string // header, drift or diff line when node is nil
	head bool   // section header: aligned with the symbols, not the names
}

type reviewModel struct {
	in     ReviewInput
	th     theme.Theme
	width  int
	height int
	ready  bool
	focus  focusArea
	button int
	on     []bool
	delOn  []bool
	clean  bool
	ups    *view.Section
	dels   *view.Section
	diffs  map[rowKey]string
	open   map[rowKey]bool
	filter textinput.Model
	lines  []line
	cursor int // index into lines; always a row
	offset int
	done   bool
	ok     bool
	alt    bool
	// pulling marks uploads p is merging; pullErr what it could not merge.
	pulling  map[int]bool
	pullErr  map[int]string
	conflict bool
	// massOK: m confirmed the deletes; mass caches MassDelete for massSel.
	massOK  bool
	mass    string
	massSel []bool
}

func newReview(in ReviewInput, width, height int) *reviewModel {
	if in.Verb == "" {
		in.Verb = "Upload"
	}
	m := &reviewModel{in: in, th: in.Theme, width: width, height: height, clean: in.Clean,
		diffs: map[rowKey]string{}, open: map[rowKey]bool{}, pulling: map[int]bool{}, pullErr: map[int]string{}}
	m.on = make([]bool, len(in.Plan.Files))
	for i, f := range in.Plan.Files {
		m.on[i] = !f.Off
	}
	m.delOn = make([]bool, len(in.Plan.Deletes))
	for i := range m.delOn {
		d := in.Plan.Deletes[i]
		m.delOn[i] = in.Whole || ((in.Armed || d.CaseOf != "") && !d.ByHand())
	}
	// The list starts grouped like the printed plan.
	budget := in.Plan.Budget
	if budget <= 0 {
		budget = view.DefaultBudget
	}
	m.ups = view.NewSection(in.Plan.Files, budget, false)
	m.dels = view.NewSection(in.Plan.Deletes, max(4, budget/3), false)
	m.filter = textinput.New()
	theme.ApplyTextInput(in.Theme, &m.filter)
	m.filter.Prompt = "/ "
	m.fixButton()
	m.rebuild()
	return m
}

func (m *reviewModel) cancelIdx() int { return len(m.buttons()) - 1 }

// RunReview shows the action row below the printed plan and returns the
// confirmed selection, or ErrCancelled.
func RunReview(ctx context.Context, in ReviewInput, width, height int) (ReviewResult, error) {
	FlushInput()
	m := newReview(in, width, height)
	final, err := run(ctx, m)
	if err != nil {
		return ReviewResult{}, err
	}
	fm := final.(*reviewModel)
	if fm.conflict {
		return ReviewResult{Conflict: true}, nil
	}
	if !fm.ok {
		return ReviewResult{}, ErrCancelled
	}
	return fm.result(), nil
}

func (m *reviewModel) result() ReviewResult {
	return ReviewResult{Files: append([]bool(nil), m.on...), Deletes: append([]bool(nil), m.delOn...), Clean: m.clean, Alt: m.alt,
		AllowMassDelete: m.massOK && m.massDelete() != ""}
}

func (m *reviewModel) Init() tea.Cmd {
	return tea.Tick(armDelay, func(time.Time) tea.Msg { return readyMsg{} })
}

// files returns the plan with the current selection applied.
func (m *reviewModel) files() (ups, dels []view.File) {
	ups = append([]view.File(nil), m.in.Plan.Files...)
	for i := range ups {
		ups[i].Off = !m.on[i]
	}
	dels = append([]view.File(nil), m.in.Plan.Deletes...)
	for i := range dels {
		dels[i].Off = !m.delOn[i]
	}
	return ups, dels
}

func (m *reviewModel) counts() (n, d int, size int64) {
	for i, on := range m.on {
		if on {
			n++
			size += m.in.Plan.Files[i].Size
		}
	}
	for _, on := range m.delOn {
		if on {
			d++
		}
	}
	return n, d, size
}

// blocked explains why the primary button is off.
func (m *reviewModel) blocked() string {
	n, d, _ := m.counts()
	if n+d+m.in.Extra == 0 {
		return "nothing selected"
	}
	if m.in.Force {
		return ""
	}
	drift := 0
	for i, f := range m.in.Plan.Files {
		if m.on[i] && f.Drift != "" {
			drift++
		}
	}
	for i, f := range m.in.Plan.Deletes {
		if m.delOn[i] && f.Drift != "" {
			drift++
		}
	}
	if drift > 0 {
		return fmt.Sprintf("%d selected %s changed on the server", drift, plural(drift, "file"))
	}
	if md := m.massDelete(); md != "" && !m.massOK {
		return md
	}
	return ""
}

// massDelete is MassDelete for the selected deletes, computed once per selection.
func (m *reviewModel) massDelete() string {
	if m.in.MassDelete == nil {
		return ""
	}
	if m.massSel == nil || !slices.Equal(m.massSel, m.delOn) {
		m.massSel = append([]bool{}, m.delOn...)
		m.mass = m.in.MassDelete(m.massSel)
	}
	return m.mass
}

// massBlocked reports whether only the extra step for deletes holds the button.
func (m *reviewModel) massBlocked() bool {
	b := m.blocked()
	return b != "" && b == m.massDelete()
}

func plural(n int, s string) string {
	if n == 1 {
		return s
	}
	return s + "s"
}

func (m *reviewModel) question() (string, string) {
	n, d, size := m.counts()
	if b := m.blocked(); b != "" && n+d+m.in.Extra > 0 {
		if m.massBlocked() {
			if m.in.Whole {
				return b, "is the base on the wrong branch or commit? m confirms the deletes"
			}
			return b, "is the base on the wrong branch or commit? m confirms the deletes, d leaves them out"
		}
		if m.in.Pull != nil {
			return b, "deselect, p on a row merges the server's change, or re-run with --force"
		}
		return b, "deselect, or re-run with --force"
	}
	var q string
	if m.in.Ask != nil {
		q = m.in.Ask(n, d, size)
	} else {
		q = fmt.Sprintf("%s %d %s", m.in.Verb, n, plural(n, "file"))
		if d > 0 {
			q += fmt.Sprintf(" and delete %d", d)
		}
		q += " to " + m.in.Target + "?"
	}
	meta := []string{}
	if m.in.Env != "" {
		meta = append(meta, m.in.Env)
	}
	if size > 0 {
		meta = append(meta, format.Size(size))
	}
	if m.massOK && m.massDelete() != "" {
		meta = append(meta, "unusually many deletes confirmed")
	}
	if m.in.Leftovers > 0 {
		if m.clean {
			meta = append(meta, fmt.Sprintf("removes %d leftover temp %s first", m.in.Leftovers, plural(m.in.Leftovers, "file")))
		} else {
			meta = append(meta, fmt.Sprintf("%d leftover temp %s stay", m.in.Leftovers, plural(m.in.Leftovers, "file")))
		}
	}
	return q, strings.Join(meta, " "+m.th.Glyphs.Sep+" ")
}

func (m *reviewModel) buttons() []view.Button {
	bs := []view.Button{{Label: m.in.Verb, Off: m.blocked() != ""}}
	if m.in.Alt != "" {
		bs = append(bs, view.Button{Label: m.in.Alt})
	}
	return append(bs, view.Button{Label: "Cancel"})
}

// rebuild recomputes the list lines from the open folders, filter and diffs.
func (m *reviewModel) rebuild() {
	var cur *view.Node
	curDel := false
	if m.cursor < len(m.lines) {
		cur, curDel = m.lines[m.cursor].node, m.lines[m.cursor].del
	}
	m.lines = nil
	add := func(sec *view.Section, del bool) {
		var rows []*view.Node
		if q := m.filter.Value(); q != "" {
			paths := make([]string, len(sec.Files))
			for i, f := range sec.Files {
				paths[i] = f.Path
			}
			rows = sec.Tree.Filter(paths, q)
		} else {
			rows = sec.Rows()
		}
		for _, n := range rows {
			m.lines = append(m.lines, line{node: n, del: del})
			if n.Dir {
				continue
			}
			f := sec.Files[n.Index]
			if f.Drift != "" {
				m.lines = append(m.lines, line{text: m.th.Styles.Fail.Render(m.th.Glyphs.Warn + " " + f.Drift)})
			}
			if f.Risky != "" {
				m.lines = append(m.lines, line{text: m.th.Styles.Warn.Render(m.th.Glyphs.Warn + " " + view.RiskyLine(f.Risky))})
			}
			if f.ByHand() && del {
				m.lines = append(m.lines, line{text: m.th.Styles.Muted.Render(f.ByHandHint())})
			}
			switch {
			case del:
			case m.pulling[n.Index]:
				m.lines = append(m.lines, line{text: m.th.Styles.Muted.Render("merging with the server" + m.th.Glyphs.Ellipsis)})
			case m.pullErr[n.Index] != "":
				m.lines = append(m.lines, line{text: m.th.Styles.Warn.Render(m.th.Glyphs.Warn + " " + m.pullErr[n.Index])})
			case f.Pulled && m.in.Pull != nil:
				m.lines = append(m.lines, line{text: m.th.Styles.Muted.Render(view.PulledHint)})
			}
			k := rowKey{del, n.Index}
			if m.open[k] {
				d, ok := m.diffs[k]
				switch {
				case !ok:
					m.lines = append(m.lines, line{text: m.th.Styles.Muted.Render("loading diff" + m.th.Glyphs.Ellipsis)})
				case d == "":
					m.lines = append(m.lines, line{text: m.th.Styles.Muted.Render("no text diff (binary, include file or unchanged)")})
				default:
					for _, l := range view.DiffLines(m.th, d, m.listWidth()-6, 400) {
						m.lines = append(m.lines, line{text: l})
					}
				}
			}
		}
	}
	add(m.ups, false)
	if len(m.in.Plan.Deletes) > 0 {
		head := "Deletes on the server"
		if n := len(m.lines); n > 0 {
			m.lines = append(m.lines, line{text: ""})
		}
		m.lines = append(m.lines, line{text: m.th.Styles.Muted.Render(head), head: true})
		add(m.dels, true)
	}
	m.cursor = 0
	for i, l := range m.lines {
		if l.node != nil && l.node == cur && l.del == curDel {
			m.cursor = i
			break
		}
	}
	if m.lines != nil && m.lines[m.cursor].node == nil {
		m.moveCursor(1)
	}
	m.scroll()
}

func (m *reviewModel) listWidth() int {
	if m.width <= 0 {
		return 100
	}
	return m.width - 1
}

// listHeight is how many lines the list may use.
func (m *reviewModel) listHeight() int {
	h := 16
	if m.height > 0 {
		h = min(h, max(4, m.height-6))
	}
	return max(1, min(h, len(m.lines)))
}

func (m *reviewModel) isRow(i int) bool { return i >= 0 && i < len(m.lines) && m.lines[i].node != nil }

// moveCursor moves by delta rows, skipping lines that are not rows.
func (m *reviewModel) moveCursor(delta int) bool {
	step := 1
	if delta < 0 {
		step, delta = -1, -delta
	}
	moved := false
	for ; delta > 0; delta-- {
		i := m.cursor + step
		for i >= 0 && i < len(m.lines) && !m.isRow(i) {
			i += step
		}
		if !m.isRow(i) {
			break
		}
		m.cursor, moved = i, true
	}
	return moved
}

// scroll keeps the cursor and, when there is room, its open diff in view.
func (m *reviewModel) scroll() {
	h := m.listHeight()
	if m.cursor < m.offset {
		m.offset = m.cursor
	}
	end := m.cursor
	for end+1 < len(m.lines) && !m.isRow(end+1) && m.lines[end+1].text != "" {
		end++
	}
	if end-h+1 > m.offset {
		m.offset = min(m.cursor, end-h+1)
	}
	if m.cursor >= m.offset+h {
		m.offset = m.cursor - h + 1
	}
	m.offset = max(0, min(m.offset, len(m.lines)-h))
}

func (m *reviewModel) current() (*view.Node, bool) {
	if !m.isRow(m.cursor) {
		return nil, false
	}
	return m.lines[m.cursor].node, m.lines[m.cursor].del
}

// toggle flips the file or every file of the folder under the cursor; a
// folder leaves guarded risky files off.
func (m *reviewModel) toggle() {
	n, del := m.current()
	if n == nil {
		return
	}
	sel := m.on
	if del {
		sel = m.delOn
	}
	idx := []int{n.Index}
	if n.Dir {
		idx = nil
		for _, i := range n.Files {
			if sel[i] || !m.guarded(del, i) {
				idx = append(idx, i)
			}
		}
	}
	all := true
	for _, i := range idx {
		all = all && sel[i]
	}
	for _, i := range idx {
		sel[i] = !all
	}
}

// guarded reports whether row i is selected only on its own row, never
// through a folder: a risky upload left out by default (ADR 033), or a
// delete of a file uploaded uncommitted (ADR 036) or no longer in git (ADR 055).
func (m *reviewModel) guarded(del bool, i int) bool {
	if del {
		return m.in.Plan.Deletes[i].ByHand()
	}
	f := m.in.Plan.Files[i]
	return f.Risky != "" && f.Off
}

// pullable reports whether p can merge a server change into some row.
func (m *reviewModel) pullable() bool {
	if m.in.Pull == nil {
		return false
	}
	for _, f := range m.in.Plan.Files {
		if f.Drift != "" {
			return true
		}
	}
	return false
}

func (m *reviewModel) risky() int {
	n := 0
	for _, f := range m.in.Plan.Files {
		if f.Risky != "" {
			n++
		}
	}
	return n
}

// toggleRisky selects every risky upload, or deselects them when all are on.
func (m *reviewModel) toggleRisky() {
	all := true
	for i, f := range m.in.Plan.Files {
		if f.Risky != "" {
			all = all && m.on[i]
		}
	}
	for i, f := range m.in.Plan.Files {
		if f.Risky != "" {
			m.on[i] = !all
		}
	}
}

// armDeletes selects every delete, or deselects them when any is on. Deletes
// of files uploaded uncommitted are left as they are.
func (m *reviewModel) armDeletes() {
	any := false
	for i, on := range m.delOn {
		any = any || (on && !m.guarded(true, i))
	}
	for i := range m.delOn {
		if !m.guarded(true, i) {
			m.delOn[i] = !any
		}
	}
}

func (m *reviewModel) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width, m.height = msg.Width, msg.Height
		m.rebuild()
		return m, nil
	case readyMsg:
		m.ready = true
		return m, nil
	case diffMsg:
		m.diffs[msg.key] = msg.text
		m.rebuild()
		return m, nil
	case pullMsg:
		return m.pulled(msg)
	case tea.KeyMsg:
		if msg.String() == "ctrl+c" {
			return m.finish(false)
		}
		if !m.ready {
			return m, nil // typed before the question was shown
		}
		switch m.focus {
		case focusFilter:
			return m.filterKey(msg)
		case focusList:
			return m.listKey(msg)
		}
		return m.buttonKey(msg)
	}
	return m, nil
}

func (m *reviewModel) finish(ok bool) (tea.Model, tea.Cmd) {
	m.ok, m.done = ok, true
	if !ok {
		m.button = m.cancelIdx()
	}
	return m, tea.Quit
}

func (m *reviewModel) finishAlt() (tea.Model, tea.Cmd) {
	m.ok, m.alt, m.done, m.button = true, true, true, 1
	return m, tea.Quit
}

func (m *reviewModel) common(s string) (tea.Cmd, bool) {
	if m.in.Whole && (s == "d" || s == "r") {
		return nil, true
	}
	switch s {
	case "m":
		if m.massDelete() != "" {
			m.massOK = !m.massOK
			if m.massOK && m.focus == focusButtons && m.blocked() == "" {
				m.button = 0
			}
		}
		return nil, true
	case "d":
		if len(m.delOn) > 0 {
			m.armDeletes()
			m.rebuild()
		}
		return nil, true
	case "r":
		if m.risky() > 0 {
			m.toggleRisky()
			m.rebuild()
		}
		return nil, true
	case "x":
		if m.in.Leftovers > 0 {
			m.clean = !m.clean
		}
		return nil, true
	case "v":
		p := m.in.Plan
		p.Files, p.Deletes = m.files()
		p.Flat = true
		return tea.Println(view.PlanCard(m.th, p, m.width) + "\n"), true
	}
	return nil, false
}

func (m *reviewModel) buttonKey(k tea.KeyMsg) (tea.Model, tea.Cmd) {
	s := k.String()
	if cmd, ok := m.common(s); ok {
		m.fixButton()
		return m, cmd
	}
	n := len(m.buttons())
	switch s {
	case "right", "tab", "l":
		m.button = (m.button + 1) % n
		if m.button == 0 && m.blocked() != "" {
			m.button = 1
		}
	case "left", "shift+tab", "h":
		m.button = (m.button + n - 1) % n
		if m.button == 0 && m.blocked() != "" {
			m.button = n - 1
		}
	case "enter", " ":
		switch {
		case m.button == m.cancelIdx():
			return m.finish(false)
		case m.button == 1 && m.in.Alt != "":
			return m.finishAlt()
		case m.blocked() == "":
			return m.finish(true)
		}
	case "y":
		if m.blocked() == "" {
			return m.finish(true)
		}
	case "n", "esc", "q":
		return m.finish(false)
	case m.in.AltKey:
		if m.in.AltKey != "" {
			return m.finishAlt()
		}
	case "up", "k", "pgup", "home":
		if len(m.lines) > 0 {
			m.focus = focusList
			if s == "home" {
				m.cursor = 0
				m.moveCursor(1)
				m.moveCursor(-1)
			}
			m.scroll()
		}
	}
	return m, nil
}

// fixButton keeps focus off a disabled primary button.
func (m *reviewModel) fixButton() {
	if m.button == 0 && m.blocked() != "" {
		m.button = m.cancelIdx()
	}
}

func (m *reviewModel) listKey(k tea.KeyMsg) (tea.Model, tea.Cmd) {
	s := k.String()
	if cmd, ok := m.common(s); ok {
		return m, cmd
	}
	page := max(1, m.listHeight()-1)
	switch s {
	case "esc":
		if n, del := m.current(); n != nil && m.open[rowKey{del, n.Index}] && !n.Dir {
			delete(m.open, rowKey{del, n.Index})
			m.rebuild()
			break
		}
		if m.filter.Value() != "" {
			m.filter.SetValue("")
			m.rebuild()
			break
		}
		m.focus = focusButtons
		m.button = 0
		m.fixButton()
	case "up", "k":
		m.moveCursor(-1)
	case "down", "j":
		if !m.moveCursor(1) {
			m.focus = focusButtons
			m.fixButton()
		}
	case "pgup", "ctrl+b":
		m.moveCursor(-page)
	case "pgdown", "ctrl+f":
		m.moveCursor(page)
	case "home", "g":
		m.cursor = 0
		if !m.isRow(0) {
			m.moveCursor(1)
		}
	case "end", "G":
		m.cursor = len(m.lines) - 1
		if !m.isRow(m.cursor) {
			m.moveCursor(-1)
		}
	case " ", "space":
		if !m.in.Whole {
			m.toggle()
			m.rebuild()
		}
	case "right", "l":
		if n, del := m.current(); n != nil && n.Dir {
			m.section(del).Open[n.Path] = true
			m.rebuild()
		}
	case "left", "h":
		m.collapse()
	case "enter":
		n, del := m.current()
		if n == nil {
			break
		}
		if n.Dir {
			sec := m.section(del)
			sec.Open[n.Path] = !sec.Open[n.Path]
			m.rebuild()
			break
		}
		key := rowKey{del, n.Index}
		if m.open[key] {
			delete(m.open, key)
			m.rebuild()
			break
		}
		m.open[key] = true
		m.rebuild()
		if _, ok := m.diffs[key]; !ok && m.in.Diff != nil {
			fn := m.in.Diff
			return m, func() tea.Msg { return diffMsg{key: key, text: fn(key.del, key.i)} }
		}
		if m.in.Diff == nil {
			m.diffs[key] = ""
			m.rebuild()
		}
	case "/":
		m.focus = focusFilter
		return m, m.filter.Focus()
	case "p":
		cmd := m.pull()
		m.scroll()
		return m, cmd
	}
	m.scroll()
	return m, nil
}

// pull runs p on the upload under the cursor when the server changed it.
func (m *reviewModel) pull() tea.Cmd {
	n, del := m.current()
	if m.in.Pull == nil || n == nil || n.Dir || del || m.pulling[n.Index] || m.in.Plan.Files[n.Index].Drift == "" {
		return nil
	}
	i, fn := n.Index, m.in.Pull
	m.pulling[i] = true
	delete(m.pullErr, i)
	m.rebuild()
	return func() tea.Msg { return pullMsg{i: i, res: fn(i)} }
}

// pulled shows the merged row, or ends the review on a conflict.
func (m *reviewModel) pulled(msg pullMsg) (tea.Model, tea.Cmd) {
	delete(m.pulling, msg.i)
	switch {
	case msg.res.Conflict:
		m.conflict, m.done = true, true
		m.button = m.cancelIdx()
		return m, tea.Quit
	case msg.res.Err != "":
		m.pullErr[msg.i] = msg.res.Err
	default:
		f := msg.res.File
		f.Off = !m.on[msg.i]
		m.in.Plan.Files[msg.i] = f
		m.ups.Files[msg.i] = f
		delete(m.diffs, rowKey{false, msg.i})
		if m.open[rowKey{false, msg.i}] && m.in.Diff != nil {
			key, fn := rowKey{false, msg.i}, m.in.Diff
			m.rebuild()
			m.fixButton()
			return m, func() tea.Msg { return diffMsg{key: key, text: fn(false, key.i)} }
		}
	}
	m.rebuild()
	m.fixButton()
	return m, nil
}

func (m *reviewModel) section(del bool) *view.Section {
	if del {
		return m.dels
	}
	return m.ups
}

// collapse closes the folder that holds the cursor row.
func (m *reviewModel) collapse() {
	n, del := m.current()
	if n == nil || m.filter.Value() != "" {
		return
	}
	sec := m.section(del)
	for p := n.Parent; p != nil && p.Path != ""; p = p.Parent {
		if sec.Open[p.Path] {
			delete(sec.Open, p.Path)
			m.rebuild()
			for i, l := range m.lines {
				if l.node == p && l.del == del {
					m.cursor = i
				}
			}
			m.scroll()
			return
		}
	}
}

func (m *reviewModel) filterKey(k tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch k.String() {
	case "esc":
		m.filter.SetValue("")
		m.filter.Blur()
		m.focus = focusList
		m.rebuild()
		return m, nil
	case "enter", "down", "up":
		m.filter.Blur()
		m.focus = focusList
		return m, nil
	}
	var cmd tea.Cmd
	m.filter, cmd = m.filter.Update(k)
	m.cursor = 0
	m.rebuild()
	return m, cmd
}

const indent = "  "

func (m *reviewModel) View() string {
	th := m.th
	w := m.listWidth()
	var out []string
	if m.focus != focusButtons && !m.done {
		out = append(out, m.listView(w)...)
		out = append(out, "")
	}
	q, meta := m.question()
	if m.blocked() != "" && m.blocked() != "nothing selected" {
		for _, l := range view.Parts(th, []view.Part{view.Warn(th, q), view.Muted(meta)}, w-2) {
			out = append(out, indent+l)
		}
	} else {
		for _, l := range view.Question(th, q, meta, w-2) {
			out = append(out, indent+l)
		}
	}
	out = append(out, indent+view.Buttons(th, m.buttons(), m.buttonFocus()))
	if m.done {
		return strings.Join(out, "\n") + "\n"
	}
	out = append(out, indent+m.hint(w-2))
	return strings.Join(out, "\n")
}

func (m *reviewModel) buttonFocus() int {
	if m.focus != focusButtons && !m.done {
		return -1
	}
	return m.button
}

func (m *reviewModel) hint(w int) string {
	g := m.th.Glyphs
	var pairs []string
	switch m.focus {
	case focusFilter:
		pairs = []string{"enter", "keep filter", "esc", "clear"}
	case focusList:
		lr := "←→"
		if m.th.ASCII {
			lr = "left/right"
		}
		pairs = []string{"space", "toggle", "enter", "diff", lr, "folder", "/", "filter"}
		if m.in.Whole {
			pairs = pairs[2:]
		}
		if m.pullable() {
			pairs = append(pairs, "p", "pull")
		}
		if len(m.delOn) > 0 && !m.in.Whole {
			pairs = append(pairs, "d", "deletes")
		}
		if m.risky() > 0 && !m.in.Whole {
			pairs = append(pairs, "r", "risky")
		}
		if m.massDelete() != "" {
			pairs = append(pairs, "m", "many deletes")
		}
		pairs = append(pairs, "esc", "back")
	default:
		pairs = []string{"enter", strings.ToLower(m.buttons()[m.button].Label), "esc", "cancel"}
		if m.in.AltKey != "" {
			pairs = append(pairs, m.in.AltKey, strings.ToLower(m.in.Alt))
		}
		if m.massDelete() != "" {
			pairs = append(pairs, "m", "many deletes") // before the others: the narrow bar keeps it
		}
		if len(m.lines) > 0 {
			pairs = append(pairs, g.Up, "files", "v", "list all")
		}
		if len(m.delOn) > 0 && !m.in.Whole {
			pairs = append(pairs, "d", "deletes")
		}
		if m.risky() > 0 && !m.in.Whole {
			pairs = append(pairs, "r", "risky")
		}
		if m.in.Leftovers > 0 {
			pairs = append(pairs, "x", "leftovers")
		}
	}
	return view.Hint(m.th, w, pairs...)
}

func (m *reviewModel) listView(w int) []string {
	th, st := m.th, m.th.Styles
	ups, dels := m.files()
	var rows []view.Row
	for _, l := range m.lines {
		if l.node != nil {
			rows = append(rows, m.row(ups, dels, l))
		}
	}
	lay := view.Columns(rows, w-6)
	h := m.listHeight()
	var out []string
	if m.focus == focusFilter || m.filter.Value() != "" {
		out = append(out, indent+m.filter.View())
	}
	end := min(len(m.lines), m.offset+h)
	for i := m.offset; i < end; i++ {
		l := m.lines[i]
		if l.node == nil {
			pad := indent + "    "
			if l.head || l.text == "" {
				pad = indent + "  "
			}
			out = append(out, view.Fit(th, pad+l.text, w))
			continue
		}
		cur := "  "
		if i == m.cursor {
			cur = st.Cursor.Render(th.Glyphs.Cursor) + " "
		}
		r := m.row(ups, dels, l)
		out = append(out, view.Fit(th, cur+m.check(l)+" "+lay.Render(th, r, i == m.cursor), w))
	}
	if len(m.lines) > h {
		dash := "–"
		if th.ASCII {
			dash = "-"
		}
		out = append(out, indent+st.Subtle.Render(fmt.Sprintf("%d%s%d of %d lines", m.offset+1, dash, end, len(m.lines))))
	} else if len(m.lines) == 0 {
		out = append(out, indent+st.Muted.Render("no file matches"))
	}
	return out
}

func (m *reviewModel) row(ups, dels []view.File, l line) view.Row {
	files := ups
	if l.del {
		files = dels
	}
	r := view.MakeRow(m.th, files, l.node)
	r.Drift = ""
	return r
}

// check is the checkbox of a row: on, off or partly on (folders).
func (m *reviewModel) check(l line) string {
	st, g := m.th.Styles, m.th.Glyphs
	sel := m.on
	if l.del {
		sel = m.delOn
	}
	idx := []int{l.node.Index}
	if l.node.Dir {
		idx = l.node.Files
	}
	n := 0
	for _, i := range idx {
		if sel[i] {
			n++
		}
	}
	switch {
	case n == len(idx):
		return st.OK.Render(g.Checked)
	case n == 0:
		return st.Subtle.Render(g.Unchecked)
	}
	return st.Warn.Render(g.Partial)
}
