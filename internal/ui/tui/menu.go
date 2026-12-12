package tui

import (
	"context"
	"fmt"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"github.com/rasalas/hoist/internal/ui/theme"
	"github.com/rasalas/hoist/internal/ui/view"
)

// MenuInput is a list to choose one row from (hoist demo). It scrolls with
// the list of the review.
type MenuInput struct {
	Theme            theme.Theme
	Command, Context string // the header line, part of the menu; "" for none
	Title            string
	Rows             []MenuRow
	Start            int    // the row under the cursor at first
	Enter, Leave     string // what those keys do, for the hint
}

// MenuRow is one choice.
type MenuRow struct {
	Group   string // heading above the first row that has it
	Gap     bool   // the row starts a block of its own
	Text    string
	Command string
	About   string // shown below the list while the cursor is on the row
}

type menuModel struct {
	in            MenuInput
	th            theme.Theme
	width, height int
	rows          []*view.Node // one per row, to keep the cursor over rebuilds
	list          list
	above, below  bool // a blank line above and below the list
	more          bool // the rows do not fit: a line counts them
	ready, done   bool
	cancel        bool
	picked        int
}

// RunMenu shows the menu below the current output and erases it when the
// person has decided: the row, -1 after esc, or ErrCancelled after ctrl+c.
func RunMenu(ctx context.Context, in MenuInput, width, height int) (int, error) {
	FlushInput()
	m := newMenu(in, width, height)
	if _, err := run(ctx, m, endMsg{}); err != nil {
		return -1, err
	}
	if m.cancel {
		return -1, ErrCancelled
	}
	return m.picked, nil
}

func newMenu(in MenuInput, width, height int) *menuModel {
	m := &menuModel{in: in, th: in.Theme, width: width, height: height, picked: -1}
	for i := range in.Rows {
		m.rows = append(m.rows, &view.Node{Index: i})
	}
	if in.Start >= 0 && in.Start < len(m.rows) {
		m.list.at = rowRef{node: m.rows[in.Start]}
	}
	m.measure()
	return m
}

func (m *menuModel) Init() tea.Cmd {
	return tea.Tick(armDelay, func(time.Time) tea.Msg { return readyMsg{} })
}

// cells is the width of the menu; one stays free so that no terminal wraps.
func (m *menuModel) cells() int {
	if m.width <= 0 {
		return 100
	}
	return max(12, m.width-1)
}

// left is where a row starts: below its heading, if it has one.
func left(r MenuRow) string {
	if r.Group != "" {
		return indent
	}
	return ""
}

// columns are the widths of the texts (indent included) and of the commands;
// commands is 0 when the terminal is too narrow for both.
func (m *menuModel) columns() (texts, commands int) {
	for _, r := range m.in.Rows {
		texts, commands = max(texts, len(left(r))+lipgloss.Width(r.Text)), max(commands, lipgloss.Width(r.Command))
	}
	if len(indent)+texts+2+commands > m.cells() {
		commands = 0
	}
	return texts, commands
}

// lines are the rows with their headings, and with gaps blank lines between
// the blocks.
func (m *menuModel) lines(gaps bool) []line {
	var out []line
	group := ""
	for i, r := range m.in.Rows {
		if (r.Gap || r.Group != group) && gaps && i > 0 {
			out = append(out, line{})
		}
		if r.Group != group && r.Group != "" {
			out = append(out, line{text: m.th.Styles.Muted.Render(r.Group), pad: len(indent)})
		}
		group = r.Group
		out = append(out, line{item: view.Item{Node: m.rows[i]}})
	}
	return out
}

func (m *menuModel) head() []string {
	var out []string
	if m.in.Command != "" {
		out = append(out, view.Header(m.th, m.in.Command, m.in.Context, m.cells()))
	}
	if m.in.Title != "" {
		out = append(out, view.Fit(m.th, indent+m.th.Styles.Title.Render(m.in.Title), m.cells()))
	}
	return out
}

// measure gives up blank lines before it lets the rows scroll.
func (m *menuModel) measure() {
	height := m.height
	if height <= 0 {
		height = 24
	}
	room := height - 1 - len(m.head()) - 2 // the line about the row and the hint stay
	for _, l := range []struct{ gaps, above, below bool }{{true, true, true}, {false, true, true}, {false, true, false}, {}} {
		lines, free := m.lines(l.gaps), room
		if l.above {
			free--
		}
		if l.below {
			free--
		}
		more := len(lines) > free
		m.above, m.below, m.more = l.above, l.below, more && free > 1
		if m.more {
			free-- // the line that counts them
		}
		m.list.room = max(1, min(free, len(lines)))
		m.list.set(lines)
		if !more {
			break
		}
	}
	m.show()
}

// show scrolls to the cursor, with the heading when the row is the first below one.
func (m *menuModel) show() {
	from := m.list.cursor
	for from > 0 && !m.list.isRow(from-1) {
		from--
	}
	m.list.show(from, m.list.cursor)
	m.list.show(m.list.cursor, m.list.cursor)
}

func (m *menuModel) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width, m.height = msg.Width, msg.Height
		m.measure()
	case readyMsg:
		m.ready = true
	case endMsg:
		m.cancel, m.done = true, true
		return m, tea.Quit
	case tea.KeyMsg:
		if msg.String() == "ctrl+c" {
			m.cancel, m.done = true, true
			return m, tea.Quit
		}
		if !m.ready {
			return m, nil
		}
		return m.key(msg.String())
	}
	return m, nil
}

func (m *menuModel) key(k string) (tea.Model, tea.Cmd) {
	l := &m.list
	switch k {
	case "enter", "right", "l":
		if n, _ := l.current(); n != nil {
			m.picked, m.done = n.Index, true
			return m, tea.Quit
		}
	case "esc", "q", "left", "h":
		m.done = true
		return m, tea.Quit
	case "up", "k", "shift+tab":
		l.moveTo(l.next(l.cursor, -1))
	case "down", "j", "tab":
		l.moveTo(l.next(l.cursor, 1))
	case "home", "g":
		l.moveTo(l.next(-1, 1))
	case "end", "G":
		l.moveTo(l.last())
	case "pgup", "pgdown":
		step := 1
		if k == "pgup" {
			step = -1
		}
		for range l.page() {
			if i := l.next(l.cursor, step); i >= 0 {
				l.moveTo(i)
			}
		}
	}
	m.show()
	return m, nil
}

func (m *menuModel) View() string {
	if m.done {
		return ""
	}
	th, st, w := m.th, m.th.Styles, m.cells()
	texts, commands := m.columns()
	out := m.head()
	if m.above {
		out = append(out, "")
	}
	l := &m.list
	end := min(len(l.lines), l.offset+l.room)
	for i := l.offset; i < end; i++ {
		ln := l.lines[i]
		if ln.item.Node == nil {
			out = append(out, view.Fit(th, strings.TrimRight(strings.Repeat(" ", ln.pad)+ln.text, " "), w))
			continue
		}
		r := m.in.Rows[ln.item.Node.Index]
		cursor, text := indent, st.Text.Render(r.Text)
		if i == l.cursor {
			cursor, text = st.Cursor.Render(th.Glyphs.Cursor)+" ", st.Title.Render(r.Text)
		}
		s := cursor + text
		if commands > 0 && r.Command != "" {
			s = view.Pad(s, len(indent)+texts-len(left(r))+2) + st.Muted.Render(r.Command)
		}
		s = view.Fit(th, s, w-len(left(r)))
		if i == l.cursor {
			s = th.Highlight(s, min(w, len(indent)+texts+2+commands)-len(left(r)))
		}
		out = append(out, left(r)+s)
	}
	if m.more {
		dash := "–"
		if th.ASCII {
			dash = "-"
		}
		out = append(out, indent+st.Subtle.Render(fmt.Sprintf("%d%s%d of %d lines", l.offset+1, dash, end, len(l.lines))))
	}
	if m.below {
		out = append(out, "")
	}
	return strings.Join(append(out, m.about(w), indent+m.hint(w-len(indent))), "\n")
}

// about is the line for the row under the cursor: what it shows, and the
// command when there is no column for it.
func (m *menuModel) about(w int) string {
	n, _ := m.list.current()
	if n == nil {
		return ""
	}
	st, r := m.th.Styles, m.in.Rows[n.Index]
	s := st.Muted.Render(r.About)
	if _, commands := m.columns(); commands == 0 && r.Command != "" {
		s = st.Text.Render(r.Command)
		if r.About != "" {
			s += st.Muted.Render(" " + m.th.Glyphs.Sep + " " + r.About)
		}
	}
	if s == "" {
		return ""
	}
	return view.Fit(m.th, indent+s, w)
}

func (m *menuModel) hint(w int) string {
	return view.Hint(m.th, w, "enter", m.in.Enter, m.th.Glyphs.Up+m.th.Glyphs.Down, "choose", "esc", m.in.Leave)
}
