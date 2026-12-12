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

// ReviewInput is the plan card a person selects in and confirms (ADR 056).
type ReviewInput struct {
	Theme  theme.Theme
	Verb   string // the primary button, e.g. "Upload"
	Target string // target name for the question
	Env    string // LIVE, STAGING, DEV
	Plan   view.Plan
	Armed  bool // deletes start selected
	Force  bool // files changed on the server do not block
	// AllowConflicts: files with conflict markers do not block (ADR 058).
	AllowConflicts bool
	// Leftovers is the number of temp files of an interrupted run; x removes them first.
	Leftovers int
	Clean     bool
	// Diff returns the unified diff of an upload (del false) or delete; it
	// runs off the UI goroutine. nil shows none.
	Diff func(del bool, i int) string
	// Ask phrases the question for a selection; nil uses "Upload 6 files to NAME?".
	Ask func(files, deletes int, size int64) string
	// Extra counts changes that are not rows (folders to remove), so an empty selection can still run.
	Extra int
	// Alt is an optional second button (e.g. "Edit again") chosen with AltKey.
	Alt    string
	AltKey string
	// Card returns the plan with the meta line and notes of a selection; nil
	// when they do not depend on it.
	Card func(files, deletes []bool, massOK bool) view.Plan
	// Whole runs every row as one: nothing toggles, the list only browses.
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
	// Record is the plan card with the final selection, also when cancelled.
	// The review erases itself; the caller prints this in its place.
	Record  string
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

// endMsg ends the review from outside: the run's context is done.
type endMsg struct{}

type focusArea int

const (
	focusButtons focusArea = iota
	focusList
	focusFilter
)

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
	list   list
	card   view.Plan // the plan with the meta line and notes of the selection
	lay    view.Layout
	frame  frame
	// rowCount is how many lines of list come from rows; steps, notes and
	// the diff of hoist edit can follow.
	rowCount int
	diffs    map[rowKey]string
	open     map[rowKey]bool // rows showing their diff
	filter   textinput.Model
	done     bool
	ok       bool
	alt      bool
	// pulling marks uploads p is merging; pullErr what it could not merge.
	pulling  map[int]bool
	pullErr  map[int]string
	merged   map[int]bool // rows p merged here; their diff is what came from the server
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
	in.Plan.Files = slices.Clone(in.Plan.Files) // p replaces rows
	m := &reviewModel{in: in, th: in.Theme, width: width, height: height, clean: in.Clean,
		diffs: map[rowKey]string{}, open: map[rowKey]bool{}, pulling: map[int]bool{}, pullErr: map[int]string{}, merged: map[int]bool{}}
	m.on = make([]bool, len(in.Plan.Files))
	for i, f := range in.Plan.Files {
		m.on[i] = !f.Off
	}
	m.delOn = make([]bool, len(in.Plan.Deletes))
	for i := range m.delOn {
		d := in.Plan.Deletes[i]
		m.delOn[i] = in.Whole || ((in.Armed || d.CaseOf != "") && !d.ByHand())
	}
	m.filter = textinput.New()
	theme.ApplyTextInput(in.Theme, &m.filter)
	m.filter.Prompt = "/ "
	m.list = newList(in.Plan)
	m.fixButton()
	m.rebuild()
	m.list.offset = 0
	return m
}

func (m *reviewModel) cancelIdx() int { return len(m.buttons()) - 1 }

// RunReview shows the plan card with the question below it and returns the
// confirmed selection, or ErrCancelled. Either way the result holds the
// record to print.
func RunReview(ctx context.Context, in ReviewInput, width, height int) (ReviewResult, error) {
	FlushInput()
	m := newReview(in, width, height)
	_, err := run(ctx, m, endMsg{})
	switch {
	case err != nil:
		return ReviewResult{Record: m.record()}, err
	case m.conflict:
		return ReviewResult{Record: m.record(), Conflict: true}, nil
	case !m.ok:
		return ReviewResult{Record: m.record()}, ErrCancelled
	}
	return m.result(), nil
}

func (m *reviewModel) result() ReviewResult {
	return ReviewResult{Record: m.record(), Files: slices.Clone(m.on), Deletes: slices.Clone(m.delOn), Clean: m.clean, Alt: m.alt,
		AllowMassDelete: m.massOK && m.massDelete() != ""}
}

func (m *reviewModel) Init() tea.Cmd {
	return tea.Tick(armDelay, func(time.Time) tea.Msg { return readyMsg{} })
}

// files returns the plan's rows with the current selection applied.
func (m *reviewModel) files() (ups, dels []view.File) {
	ups = slices.Clone(m.in.Plan.Files)
	for i := range ups {
		ups[i].Off = !m.on[i]
	}
	dels = slices.Clone(m.in.Plan.Deletes)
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

const nothingSelected = "nothing selected"

// blocked explains why the primary button is off.
func (m *reviewModel) blocked() string {
	n, d, _ := m.counts()
	if n+d+m.in.Extra == 0 {
		return nothingSelected
	}
	if c := m.conflicts(); c > 0 {
		return fmt.Sprintf("%d selected %s unresolved conflict markers", c, map[bool]string{true: "file has", false: "files have"}[c == 1])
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

// conflicts counts the selected uploads whose conflict markers hold the button.
func (m *reviewModel) conflicts() int {
	n := 0
	for i, f := range m.in.Plan.Files {
		if m.on[i] && f.Conflict > 0 && !m.in.AllowConflicts {
			n++
		}
	}
	return n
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
		if m.conflicts() > 0 {
			const flag = "re-run with --allow-conflict-markers"
			switch {
			case m.in.Alt != "":
				return b, m.in.AltKey + " opens the editor again; or " + flag
			case m.in.Whole:
				return b, "resolve them and push again, or " + flag
			}
			return b, "resolve them and push again, deselect, or " + flag
		}
		if m.massBlocked() {
			if m.in.Whole {
				return b, "m confirms the deletes"
			}
			return b, "m confirms the deletes, d leaves them out"
		}
		if m.in.Pull != nil {
			return b, "deselect, p on a row merges the server's change, or re-run with --force"
		}
		return b, "deselect, or re-run with --force"
	} else if b != "" {
		return "Nothing selected", m.in.Env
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

// selection is what space flips on the row under the cursor: the file, or
// the files of the folder without guarded ones that are off. on reports
// whether all of them are selected.
func (m *reviewModel) selection() (sel []bool, idx []int, on bool) {
	n, del := m.list.current()
	if n == nil || m.in.Whole {
		return nil, nil, false
	}
	sel = m.selected(del)
	for _, i := range filesOf(n) {
		if !n.Dir || sel[i] || !m.guarded(del, i) {
			idx = append(idx, i)
		}
	}
	on = true
	for _, i := range idx {
		on = on && sel[i]
	}
	return sel, idx, on
}

// toggle flips the row under the cursor.
func (m *reviewModel) toggle() {
	sel, idx, on := m.selection()
	for _, i := range idx {
		sel[i] = !on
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
	l := &m.list
	l.scrolled = false
	seen := l.visible(l.cursor)
	cmd := m.update(msg)
	m.measure()
	if seen && !l.scrolled && m.focus != focusButtons {
		l.show(l.cursor, l.cursor)
	}
	return m, cmd
}

func (m *reviewModel) update(msg tea.Msg) tea.Cmd {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width, m.height = msg.Width, msg.Height
		m.rebuild()
	case readyMsg:
		m.ready = true
	case endMsg:
		return m.finish(false)
	case diffMsg:
		m.diffs[msg.key] = msg.text
		m.rebuild()
		if n, del := m.list.current(); n != nil && !n.Dir && (rowKey{del, n.Index}) == msg.key {
			m.list.showRow()
		}
	case pullMsg:
		return m.pulled(msg)
	case tea.KeyMsg:
		if msg.String() == "ctrl+c" {
			return m.finish(false)
		}
		if !m.ready {
			return nil // typed before the question was shown
		}
		switch m.focus {
		case focusFilter:
			return m.filterKey(msg)
		case focusList:
			return m.listKey(msg)
		}
		return m.buttonKey(msg)
	}
	return nil
}

func (m *reviewModel) finish(ok bool) tea.Cmd {
	m.ok, m.done = ok, true
	return tea.Quit
}

func (m *reviewModel) finishAlt() tea.Cmd {
	m.alt = true
	return m.finish(true)
}

// common handles the keys that work on the buttons and in the list.
func (m *reviewModel) common(s string) bool {
	if m.in.Whole && (s == "d" || s == "r") {
		return true
	}
	switch s {
	case "m":
		if m.massDelete() != "" {
			m.massOK = !m.massOK
			if m.massOK && m.focus == focusButtons && m.blocked() == "" {
				m.button = 0
			}
			m.rebuild()
		}
	case "d":
		if len(m.delOn) > 0 {
			m.armDeletes()
			m.rebuild()
		}
	case "r":
		if m.risky() > 0 {
			m.toggleRisky()
			m.rebuild()
		}
	case "x":
		if m.in.Leftovers > 0 {
			m.clean = !m.clean
		}
	case "v":
		if m.list.foldable() {
			m.list.openAll(!m.list.allOpen())
			m.rebuild()
		}
	default:
		return false
	}
	return true
}

// browsable reports whether the rows are worth a cursor: they toggle, or
// have a diff. Otherwise the arrows scroll the card.
func (m *reviewModel) browsable() bool {
	return m.hasRows() && (!m.in.Whole || m.in.Diff != nil)
}

func (m *reviewModel) buttonKey(k tea.KeyMsg) tea.Cmd {
	s := k.String()
	if m.common(s) {
		m.fixButton()
		return nil
	}
	l := &m.list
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
	case "pgdown", "ctrl+f":
		l.scroll(l.page())
	case "pgup", "ctrl+b":
		l.scroll(-l.page())
	case "down", "j":
		if !m.browsable() {
			l.scroll(1)
		}
	case "up", "k":
		if !m.browsable() {
			l.scroll(-1)
			break
		}
		m.focus = focusList
		l.moveTo(l.last())
	case "home":
		if m.browsable() {
			m.focus = focusList
			l.moveTo(l.next(-1, 1))
		}
		l.scroll(-l.offset)
	}
	return nil
}

// fixButton keeps focus off a disabled primary button.
func (m *reviewModel) fixButton() {
	if m.button == 0 && m.blocked() != "" {
		m.button = m.cancelIdx()
	}
}

func (m *reviewModel) toButtons() {
	m.focus, m.button = focusButtons, 0
	m.fixButton()
}

func (m *reviewModel) listKey(k tea.KeyMsg) tea.Cmd {
	s := k.String()
	if m.common(s) {
		return nil
	}
	l := &m.list
	n, del := l.current()
	switch s {
	case "esc":
		switch {
		case n != nil && !n.Dir && m.open[rowKey{del, n.Index}]:
			delete(m.open, rowKey{del, n.Index})
			m.rebuild()
		case m.filter.Value() != "":
			m.filter.SetValue("")
			m.rebuild()
		default:
			m.toButtons()
		}
	case "up", "k":
		l.up()
	case "down", "j":
		if !l.down() {
			m.toButtons()
		}
	case "pgup", "ctrl+b":
		l.pageUp()
	case "pgdown", "ctrl+f":
		l.pageDown()
	case "home", "g":
		l.moveTo(l.next(-1, 1))
		l.scroll(-l.offset)
	case "end", "G":
		l.moveTo(l.last())
		l.showRow()
	case " ", "space":
		l.stay()
		m.toggle()
		m.rebuild()
	case "right", "l":
		if n != nil && n.Dir {
			m.unfold(true)
		}
	case "left", "h":
		switch p := l.parent(); {
		case n == nil || m.filter.Value() != "":
		case n.Dir && l.isOpen(del, n):
			m.unfold(false)
		case p >= 0:
			l.moveTo(p)
		}
	case "enter":
		switch {
		case n == nil:
		case n.Dir:
			m.unfold(!l.isOpen(del, n))
		default:
			return m.toggleDiff(rowKey{del, n.Index})
		}
	case "/":
		m.focus = focusFilter
		return m.filter.Focus()
	case "p":
		return m.pull()
	}
	return nil
}

// unfold opens or closes the folder under the cursor, which stays on it.
func (m *reviewModel) unfold(open bool) {
	l := &m.list
	l.stay()
	n, del := l.current()
	l.setOpen(del, n, open)
	m.rebuild()
	if open {
		l.show(l.cursor, l.contentEnd(l.cursor))
	}
}

// toggleDiff shows or hides the diff below a row and loads it once.
func (m *reviewModel) toggleDiff(key rowKey) tea.Cmd {
	if m.in.Diff == nil {
		return nil
	}
	m.list.stay()
	if m.open[key] {
		delete(m.open, key)
		m.rebuild()
		return nil
	}
	m.open[key] = true
	m.rebuild()
	m.list.showRow()
	if _, ok := m.diffs[key]; ok {
		return nil
	}
	return m.loadDiff(key)
}

func (m *reviewModel) loadDiff(key rowKey) tea.Cmd {
	fn := m.in.Diff
	return func() tea.Msg { return diffMsg{key: key, text: fn(key.del, key.i)} }
}

// pullable reports whether p can merge a server change into the row under the cursor.
func (m *reviewModel) pullable() bool {
	n, del := m.list.current()
	return m.in.Pull != nil && n != nil && !n.Dir && !del && !m.pulling[n.Index] && m.in.Plan.Files[n.Index].Drift != ""
}

func (m *reviewModel) pull() tea.Cmd {
	if !m.pullable() {
		return nil
	}
	m.list.stay()
	n, _ := m.list.current()
	i, fn := n.Index, m.in.Pull
	m.pulling[i] = true
	delete(m.pullErr, i)
	m.rebuild()
	m.list.showRow()
	return func() tea.Msg { return pullMsg{i: i, res: fn(i)} }
}

// pulled shows the merged row, or ends the review on a conflict.
func (m *reviewModel) pulled(msg pullMsg) tea.Cmd {
	delete(m.pulling, msg.i)
	var cmd tea.Cmd
	switch {
	case msg.res.Conflict:
		m.conflict, m.done = true, true
		return tea.Quit
	case msg.res.Err != "":
		m.pullErr[msg.i] = msg.res.Err
	default:
		m.in.Plan.Files[msg.i], m.merged[msg.i] = msg.res.File, true
		key := rowKey{false, msg.i}
		delete(m.diffs, key)
		if m.open[key] && m.in.Diff != nil {
			cmd = m.loadDiff(key)
		}
	}
	m.rebuild()
	m.fixButton()
	return cmd
}

func (m *reviewModel) filterKey(k tea.KeyMsg) tea.Cmd {
	switch k.String() {
	case "esc":
		m.filter.SetValue("")
		m.filter.Blur()
		m.focus = focusList
		m.rebuild()
		return nil
	case "enter", "down", "up":
		m.filter.Blur()
		m.focus = focusList
		return nil
	}
	var cmd tea.Cmd
	old := m.filter.Value()
	m.filter, cmd = m.filter.Update(k)
	if m.filter.Value() != old {
		m.rebuild()
	}
	return cmd
}
