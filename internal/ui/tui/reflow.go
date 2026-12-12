package tui

import (
	"bytes"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
)

// A terminal that gets narrower rewraps the frame Bubble Tea drew onto rows
// it cannot count (tmux counts erased cells, Windows Terminal drops trailing
// blanks), so the first frame after it clears the visible screen (ADR 050).
// One that gets shorter than the frame moves its top rows into the
// scrollback, and many bring them back when it grows.

// reflowMark tags the first frame after a resize; an APC string without width
// that ansi.Truncate keeps.
const reflowMark = "\x1b_hoist-reflow\x1b\\"

// reflowClear starts the marked frame at the top of a cleared screen.
const reflowClear = ansi.CursorHomePosition + ansi.EraseEntireScreen

// reflowGap is the number of blank rows above it.
const reflowGap = 2

// reflow is what the model and the output of one program know of the frame
// on screen.
type reflow struct {
	mu            sync.Mutex
	width, height int
	lines         []int  // widths of the last frame's lines
	pushed        int    // frame rows above the screen
	pulled        int    // of those, rows back on screen
	next          string // the frame Bubble Tea draws next
	narrowed      bool
}

func (r *reflow) resize(w, h int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	switch {
	case w < r.width:
		r.narrowed, r.pushed, r.pulled = true, 0, 0
	case h < r.height:
		r.pushed += max(len(r.lines)+r.pulled-h, 0)
		r.pulled = 0
	case h > r.height:
		n := min(r.pushed, h-r.height)
		r.pulled += n
		r.pushed -= n
	}
	r.width, r.height = w, h
}

// above is how many rows of the last frame are certainly above the cursor:
// its lines without the last, which is where Bubble Tea leaves the cursor,
// and the rows they must have wrapped onto.
func (r *reflow) above() int {
	n := r.pulled
	for i, w := range r.lines {
		if i == len(r.lines)-1 {
			break
		}
		n++
		if r.narrowed && r.width > 0 {
			n += max(w-1, 0) / r.width
		}
	}
	return n
}

// view marks the first frame after a resize.
func (r *reflow) view(s string) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.next = s
	if !r.narrowed && r.pulled == 0 {
		return s
	}
	// The last line is drawn even when the frame is taller than the screen.
	i := strings.LastIndexByte(s, '\n') + 1
	return s[:i] + reflowMark + s[i:]
}

// drawn remembers the frame that is on screen now.
func (r *reflow) drawn() {
	lines := strings.Split(r.next, "\n")
	if r.height > 0 && len(lines) > r.height {
		lines = lines[len(lines)-r.height:]
	}
	r.lines = r.lines[:0]
	for _, l := range lines {
		w := ansi.StringWidth(strings.TrimRight(ansi.Strip(l), " "))
		if r.width > 0 {
			w = min(w, r.width)
		}
		r.lines = append(r.lines, w)
	}
}

// up is the move to the first line of the last frame Bubble Tea starts with.
var up = regexp.MustCompile("^\x1b\\[[0-9]*A")

// frame rewrites a frame Bubble Tea is about to draw.
func (r *reflow) frame(p []byte) []byte {
	r.mu.Lock()
	defer r.mu.Unlock()
	if bytes.IndexByte(p, '\n') < 0 && !bytes.Contains(p, []byte(reflowMark)) {
		return p // a sequence on its own
	}
	defer r.drawn()
	p = wholeRows(p)
	if !bytes.Contains(p, []byte(reflowMark)) {
		return p
	}
	b := bytes.ReplaceAll(p, []byte(reflowMark), nil)
	if !r.narrowed && r.pulled == 0 {
		return b
	}
	var out bytes.Buffer
	if r.narrowed {
		out.WriteString(ansi.EraseScreenBelow)
	}
	// Row by row: tmux moves a screen cleared from its first cell into the scrollback.
	out.WriteString(strings.Repeat(ansi.EraseEntireLine+ansi.CursorUp(1), r.above()) + ansi.EraseEntireLine)
	if r.narrowed {
		out.WriteString(reflowClear)
		// tmux pushes a row off the screen for every one that wraps; the next time these.
		next := strings.Count(r.next, "\n") + 1
		out.WriteString(strings.Repeat("\n", min(max(r.height-next, 0), reflowGap)))
	}
	out.Write(up.ReplaceAll(b, nil))
	r.narrowed, r.pulled = false, 0
	return out.Bytes()
}

// wholeRows erases each row before it is drawn instead of only what is right
// of the new text: tmux counts cells erased that way when it rewraps.
func wholeRows(p []byte) []byte {
	rows := bytes.Split(p, []byte{'\n'})
	for i, row := range rows {
		if bytes.Contains(row, []byte(ansi.EraseLineRight)) {
			n := len(up.Find(row))
			rows[i] = slices.Concat(row[:n], []byte(ansi.EraseEntireLine), row[n:])
		}
	}
	return bytes.Join(rows, []byte{'\n'})
}

type reflowModel struct {
	tea.Model
	r *reflow
}

func (m reflowModel) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	if ws, ok := msg.(tea.WindowSizeMsg); ok {
		m.r.resize(ws.Width, ws.Height)
	}
	inner, cmd := m.Model.Update(msg)
	m.Model = inner
	return m, cmd
}

func (m reflowModel) View() string {
	return m.r.view(m.Model.View())
}

// reflowOutput stays a terminal file for Bubble Tea and passes frames through
// reflow.
type reflowOutput struct {
	*os.File
	r *reflow
}

func (o reflowOutput) Write(p []byte) (int, error) {
	if _, err := o.File.Write(o.r.frame(p)); err != nil {
		return 0, err
	}
	return len(p), nil
}

func (o reflowOutput) WriteString(s string) (int, error) { return o.Write([]byte(s)) }
