package tui

import (
	"bytes"
	"os"
	"strings"
	"sync/atomic"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
)

// A terminal that gets narrower rewraps the frame Bubble Tea drew onto rows
// it cannot count (tmux counts erased cells, Windows Terminal drops trailing
// blanks), so the first frame after it clears the visible screen (ADR 050).

// reflowMark tags that frame; an APC string without width that
// ansi.Truncate keeps.
const reflowMark = "\x1b_hoist-reflow\x1b\\"

// reflowClear starts the marked frame at the top of a cleared screen.
const reflowClear = ansi.CursorHomePosition + ansi.EraseEntireScreen

type reflowModel struct {
	tea.Model
	narrowed *atomic.Bool
	width    int
}

func (m reflowModel) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	if ws, ok := msg.(tea.WindowSizeMsg); ok {
		if ws.Width < m.width {
			m.narrowed.Store(true)
		}
		m.width = ws.Width
	}
	inner, cmd := m.Model.Update(msg)
	m.Model = inner
	return m, cmd
}

func (m reflowModel) View() string {
	s := m.Model.View()
	if !m.narrowed.Load() {
		return s
	}
	// The last line is drawn even when the frame is taller than the screen.
	i := strings.LastIndexByte(s, '\n') + 1
	return s[:i] + reflowMark + s[i:]
}

// reflowOutput stays a terminal file for Bubble Tea and turns the mark into
// the clear.
type reflowOutput struct {
	*os.File
	narrowed *atomic.Bool
}

func (o reflowOutput) Write(p []byte) (int, error) {
	if !bytes.Contains(p, []byte(reflowMark)) {
		return o.File.Write(p)
	}
	b := bytes.ReplaceAll(p, []byte(reflowMark), nil)
	if o.narrowed.Swap(false) {
		b = append([]byte(reflowClear), b...)
	}
	if _, err := o.File.Write(b); err != nil {
		return 0, err
	}
	return len(p), nil
}

func (o reflowOutput) WriteString(s string) (int, error) { return o.Write([]byte(s)) }
