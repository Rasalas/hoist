package tui

import (
	"context"
	"fmt"
	"io"
	"path"
	"sort"
	"strings"

	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/rasalas/hoist/internal/remote"
	"github.com/rasalas/hoist/internal/ui/format"
	"github.com/rasalas/hoist/internal/ui/theme"
	"github.com/rasalas/hoist/internal/ui/view"
)

// PickMode is what the navigator is for.
type PickMode int

const (
	PickDir  PickMode = iota // choose a folder (hoist init)
	PickFile                 // choose a file (hoist edit)
	Browse                   // look around, download and edit (hoist browse)
)

// PickerInput configures the remote navigator.
type PickerInput struct {
	Theme  theme.Theme
	Mode   PickMode
	Title  string // question above the list, e.g. "Choose the file to edit"
	Start  string // folder to open
	Target string // target name, for the create question
	Live   bool
	List   func(dir string) ([]remote.Entry, error)
	// Mkdir creates a folder through the deploy engine and returns a note
	// for the status line; nil hides n.
	Mkdir func(dir string) (string, error)
	// Download copies a file or folder to a local path and returns a note.
	Download func(e remote.Entry, dest string) (string, error)
	// LocalPath suggests where a download goes.
	LocalPath func(remotePath string) string
	// Edit runs hoist edit for a file with the terminal released.
	Edit func(remotePath string) (string, error)
}

type listedMsg struct {
	dir     string
	entries []remote.Entry
	err     error
	keep    string // entry to put the cursor on
}

type noteMsg struct {
	note string
	err  error
	dir  string // folder to reload, if any
}

type pickerStep int

const (
	stepList pickerStep = iota
	stepFilter
	stepName   // typing a new folder name
	stepCreate // confirming the new folder
	stepDest   // typing a download destination
	stepBusy   // waiting for a create or download
)

type pickerModel struct {
	in      PickerInput
	th      theme.Theme
	width   int
	height  int
	dir     string
	entries []remote.Entry
	shown   []remote.Entry // after the filter
	cursor  int
	offset  int
	step    pickerStep
	filter  textinput.Model
	input   textinput.Model
	create  string // folder awaiting confirmation
	button  int
	dlEntry remote.Entry
	loading bool
	note    string
	errNote string
	picked  string
	kept    []string // results of downloads, edits and new folders, left in scrollback
	done    bool
	cancel  bool
}

// RunPicker shows the navigator below the current output and returns the
// chosen path ("" in Browse mode), or ErrCancelled.
func RunPicker(ctx context.Context, in PickerInput, width, height int) (string, error) {
	FlushInput()
	m := newPicker(in, width, height)
	final, err := run(ctx, m, nil)
	if err != nil {
		return "", err
	}
	fm := final.(*pickerModel)
	if fm.cancel {
		return "", ErrCancelled
	}
	return fm.picked, nil
}

func newPicker(in PickerInput, width, height int) *pickerModel {
	m := &pickerModel{in: in, th: in.Theme, width: width, height: height, dir: path.Clean("/" + strings.TrimPrefix(in.Start, "/"))}
	if in.Start == "" {
		m.dir = "/"
	}
	m.filter = textinput.New()
	theme.ApplyTextInput(in.Theme, &m.filter)
	m.filter.Prompt = "/ "
	m.input = textinput.New()
	theme.ApplyTextInput(in.Theme, &m.input)
	m.loading = true
	return m
}

func (m *pickerModel) Init() tea.Cmd { return m.list(m.dir, "") }

func (m *pickerModel) list(dir, keep string) tea.Cmd {
	fn := m.in.List
	m.loading = true
	return func() tea.Msg {
		es, err := fn(dir)
		return listedMsg{dir: dir, entries: es, err: err, keep: keep}
	}
}

// rows is what the list shows: the folder itself (to pick it), then entries.
func (m *pickerModel) rows() int {
	n := len(m.shown)
	if m.in.Mode == PickDir {
		n++
	}
	return n
}

// entryAt maps a row to an entry; ok is false for the "this folder" row.
func (m *pickerModel) entryAt(i int) (remote.Entry, bool) {
	if m.in.Mode == PickDir {
		i--
	}
	if i < 0 || i >= len(m.shown) {
		return remote.Entry{}, false
	}
	return m.shown[i], true
}

func (m *pickerModel) applyFilter() {
	q := strings.ToLower(m.filter.Value())
	m.shown = m.shown[:0]
	for _, e := range m.entries {
		if m.in.Mode == PickDir && !e.IsDir {
			continue
		}
		if q == "" || strings.Contains(strings.ToLower(e.Name), q) {
			m.shown = append(m.shown, e)
		}
	}
	m.cursor = min(m.cursor, max(0, m.rows()-1))
	m.scroll()
}

func (m *pickerModel) listHeight() int {
	h := 14
	if m.height > 0 {
		h = min(h, max(4, m.height-6))
	}
	return max(1, h)
}

func (m *pickerModel) scroll() {
	h := m.listHeight()
	if m.cursor < m.offset {
		m.offset = m.cursor
	}
	if m.cursor >= m.offset+h {
		m.offset = m.cursor - h + 1
	}
	m.offset = max(0, min(m.offset, m.rows()-h))
}

func (m *pickerModel) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width, m.height = msg.Width, msg.Height
		m.scroll()
	case listedMsg:
		m.loading = false
		if msg.err != nil {
			m.errNote = fmt.Sprintf("%s: %v", msg.dir, msg.err)
			if m.entries == nil && msg.dir != "/" {
				// The start folder cannot be listed: fall back to the root.
				m.dir = "/"
				return m, m.list("/", "")
			}
			return m, nil
		}
		m.dir, m.entries, m.errNote = msg.dir, msg.entries, ""
		sortEntries(m.entries)
		m.filter.SetValue("")
		m.cursor, m.offset = 0, 0
		m.shown = nil
		m.applyFilter()
		if msg.keep != "" {
			for i := 0; i < m.rows(); i++ {
				if e, ok := m.entryAt(i); ok && e.Path == msg.keep {
					m.cursor = i
				}
			}
			m.scroll()
		}
	case noteMsg:
		m.step = stepList
		if msg.err != nil {
			m.errNote, m.note = msg.err.Error(), ""
		} else {
			m.note, m.errNote = msg.note, ""
			if msg.note != "" {
				m.kept = append(m.kept, msg.note)
			}
		}
		if msg.dir != "" {
			return m, m.list(m.dir, msg.dir)
		}
	case tea.KeyMsg:
		if msg.String() == "ctrl+c" {
			m.cancel, m.done = true, true
			return m, tea.Quit
		}
		switch m.step {
		case stepFilter:
			return m.filterKey(msg)
		case stepName, stepDest:
			return m.inputKey(msg)
		case stepCreate:
			return m.createKey(msg)
		case stepBusy:
			return m, nil
		}
		return m.listKey(msg)
	}
	return m, nil
}

func (m *pickerModel) listKey(k tea.KeyMsg) (tea.Model, tea.Cmd) {
	s := k.String()
	m.note = ""
	page := max(1, m.listHeight()-1)
	switch s {
	case "esc", "q":
		if m.filter.Value() != "" && s == "esc" {
			m.filter.SetValue("")
			m.applyFilter()
			break
		}
		m.cancel, m.done = m.in.Mode != Browse, true
		return m, tea.Quit
	case "up", "k":
		m.cursor = max(0, m.cursor-1)
	case "down", "j":
		m.cursor = min(max(0, m.rows()-1), m.cursor+1)
	case "pgup":
		m.cursor = max(0, m.cursor-page)
	case "pgdown":
		m.cursor = min(max(0, m.rows()-1), m.cursor+page)
	case "home":
		m.cursor = 0
	case "end", "G":
		m.cursor = max(0, m.rows()-1)
	case "backspace", "left", "h":
		if m.dir != "/" {
			return m, m.list(path.Dir(m.dir), m.dir)
		}
	case "enter", "right", "l":
		e, ok := m.entryAt(m.cursor)
		if !ok {
			if s == "enter" {
				return m.pick(m.dir)
			}
			break
		}
		if e.IsDir {
			return m, m.list(e.Path, "")
		}
		if m.in.Mode == PickFile && s == "enter" {
			return m.pick(e.Path)
		}
		if m.in.Mode == Browse && s == "enter" {
			m.note = e.Path + "  " + entryMeta(m.th, e)
		}
	case " ", "s":
		e, ok := m.entryAt(m.cursor)
		switch {
		case m.in.Mode == PickDir && !ok:
			return m.pick(m.dir)
		case m.in.Mode == PickDir && e.IsDir:
			return m.pick(e.Path)
		case m.in.Mode == PickFile && ok && !e.IsDir:
			return m.pick(e.Path)
		}
	case "/":
		m.step = stepFilter
		return m, m.filter.Focus()
	case "n":
		if m.in.Mkdir != nil {
			m.step = stepName
			m.input.Prompt = "New folder in " + m.dir + ": "
			m.input.SetValue("")
			return m, m.input.Focus()
		}
	case "R":
		return m, m.list(m.dir, "")
	case "g":
		if e, ok := m.entryAt(m.cursor); ok && m.in.Mode == Browse && m.in.Download != nil {
			m.dlEntry = e
			m.step = stepDest
			m.input.Prompt = "Download to: "
			def := path.Base(e.Path)
			if m.in.LocalPath != nil {
				if p := m.in.LocalPath(e.Path); p != "" {
					def = p
				}
			}
			m.input.SetValue(def)
			m.input.CursorEnd()
			return m, m.input.Focus()
		}
	case "e":
		if e, ok := m.entryAt(m.cursor); ok && !e.IsDir && m.in.Mode == Browse && m.in.Edit != nil {
			edit, p := m.in.Edit, e.Path
			var note string
			return m, tea.Exec(funcExec{func() (err error) {
				note, err = edit(p)
				return err
			}}, func(err error) tea.Msg { return noteMsg{note: note, err: err, dir: p} })
		}
	}
	m.scroll()
	return m, nil
}

func (m *pickerModel) pick(p string) (tea.Model, tea.Cmd) {
	if m.in.Mode == Browse {
		return m, nil
	}
	m.picked, m.done = p, true
	return m, tea.Quit
}

func (m *pickerModel) filterKey(k tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch k.String() {
	case "esc":
		m.filter.SetValue("")
		m.filter.Blur()
		m.step = stepList
		m.applyFilter()
		return m, nil
	case "enter", "up", "down":
		m.filter.Blur()
		m.step = stepList
		return m, nil
	}
	var cmd tea.Cmd
	m.filter, cmd = m.filter.Update(k)
	m.cursor = 0
	if m.in.Mode == PickDir && m.filter.Value() != "" {
		m.cursor = 1 // the first match, not the folder itself
	}
	m.applyFilter()
	return m, cmd
}

func (m *pickerModel) inputKey(k tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch k.String() {
	case "esc":
		m.input.Blur()
		m.step = stepList
		return m, nil
	case "enter":
		v := strings.TrimSpace(m.input.Value())
		if v == "" {
			return m, nil
		}
		m.input.Blur()
		if m.step == stepDest {
			m.step = stepBusy
			fn, e := m.in.Download, m.dlEntry
			m.note = "Downloading " + e.Path + m.th.Glyphs.Ellipsis
			return m, func() tea.Msg {
				note, err := fn(e, v)
				return noteMsg{note: note, err: err}
			}
		}
		if strings.Contains(v, "/") || v == "." || v == ".." {
			m.errNote = "a folder name cannot contain a slash"
			m.step = stepList
			return m, nil
		}
		m.create = path.Join(m.dir, v)
		m.step, m.button = stepCreate, 0
		return m, nil
	}
	var cmd tea.Cmd
	m.input, cmd = m.input.Update(k)
	return m, cmd
}

func (m *pickerModel) createKey(k tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch k.String() {
	case "left", "right", "tab", "shift+tab", "h", "l":
		m.button = 1 - m.button
	case "y":
		m.button = 0
		fallthrough
	case "enter":
		if m.button == 1 {
			m.step = stepList
			return m, nil
		}
		m.step = stepBusy
		fn, d := m.in.Mkdir, m.create
		m.note = "Creating " + d + m.th.Glyphs.Ellipsis
		return m, func() tea.Msg {
			note, err := fn(d)
			return noteMsg{note: note, err: err, dir: d}
		}
	case "esc", "n", "q":
		m.step = stepList
	}
	return m, nil
}

func (m *pickerModel) View() string {
	th, st := m.th, m.th.Styles
	w := m.width - 1
	if m.width <= 0 {
		w = 100
	}
	if m.done {
		var out []string
		for _, n := range m.kept {
			for _, l := range view.Parts(th, []view.Part{view.OK(th, n)}, w-2) {
				out = append(out, indent+l)
			}
		}
		switch {
		case m.cancel:
			out = append(out, indent+st.Muted.Render("Cancelled"))
		case m.picked != "":
			out = append(out, view.Fit(th, indent+st.Muted.Render("Selected ")+st.Title.Render(m.picked), w))
		}
		if len(out) == 0 {
			return ""
		}
		return strings.Join(out, "\n") + "\n"
	}
	var out []string
	if m.in.Title != "" {
		out = append(out, view.Fit(th, indent+st.Title.Render(m.in.Title), w))
	}
	head := st.Folder.Render(m.dir)
	if m.loading {
		head += "  " + st.Muted.Render("loading"+th.Glyphs.Ellipsis)
	}
	out = append(out, view.Fit(th, indent+head, w))
	if m.step == stepFilter || m.filter.Value() != "" {
		out = append(out, indent+m.filter.View())
	}
	h := m.listHeight()
	end := min(m.rows(), m.offset+h)
	nameW := 0
	for i := m.offset; i < end; i++ {
		if e, ok := m.entryAt(i); ok {
			n := len([]rune(e.Name))
			if e.IsDir {
				n++
			}
			nameW = max(nameW, min(n, 40))
		}
	}
	for i := m.offset; i < end; i++ {
		cur := "  "
		if i == m.cursor {
			cur = st.Cursor.Render(th.Glyphs.Cursor) + " "
		}
		e, ok := m.entryAt(i)
		var line string
		switch {
		case !ok:
			line = st.Muted.Render("./  (this folder)")
		case e.IsDir:
			line = view.Pad(st.Folder.Render(e.Name+"/"), nameW) + "  " + view.LPad("", 9) + "  " + st.Subtle.Render(dateOf(e))
		default:
			name := st.PathBase.Render(e.Name)
			if i == m.cursor {
				name = st.PathBase.Bold(true).Render(e.Name)
			}
			line = view.Pad(name, nameW) + "  " + view.LPad(st.Muted.Render(format.Size(e.Size)), 9) + "  " + st.Subtle.Render(dateOf(e))
		}
		if ok && e.LinkTarget != "" {
			line += "  " + st.Muted.Render(th.Glyphs.Renamed+" "+e.LinkTarget)
		}
		out = append(out, view.Fit(th, cur+line, w))
	}
	if m.rows() == 0 && !m.loading {
		empty := "empty folder"
		if m.filter.Value() != "" {
			empty = "nothing matches"
		} else if m.in.Mode == PickDir && len(m.entries) > 0 {
			empty = "no folders here"
		}
		out = append(out, indent+"  "+st.Muted.Render(empty))
	}
	if m.rows() > h {
		out = append(out, indent+st.Subtle.Render(fmt.Sprintf("%d of %d", m.cursor+1, m.rows())))
	}
	switch m.step {
	case stepName, stepDest:
		out = append(out, indent+m.input.View())
	case stepCreate:
		q := "Create " + m.create + " on " + m.in.Target + "?"
		meta := "staging"
		if m.in.Live {
			meta = "LIVE"
		}
		meta += " " + th.Glyphs.Sep + " backed up; hoist rollback removes it while empty"
		for _, l := range view.Question(th, q, meta, w-2) {
			out = append(out, indent+l)
		}
		out = append(out, indent+view.Buttons(th, []view.Button{{Label: "Create"}, {Label: "Cancel"}}, m.button))
	}
	var note []view.Part
	switch {
	case m.errNote != "":
		note = []view.Part{view.Bad(th, m.errNote)}
	case m.note != "":
		note = []view.Part{view.Muted(m.note)}
	}
	for _, l := range view.Parts(th, note, w-2) {
		out = append(out, indent+l)
	}
	out = append(out, indent+m.hint(w-2))
	return strings.Join(out, "\n")
}

func (m *pickerModel) hint(w int) string {
	switch m.step {
	case stepFilter:
		return view.Hint(m.th, w, "enter", "keep", "esc", "clear")
	case stepName, stepDest:
		return view.Hint(m.th, w, "enter", "ok", "esc", "back")
	case stepCreate:
		return view.Hint(m.th, w, "enter", "choose", "esc", "back")
	case stepBusy:
		return ""
	}
	lr := "←"
	if m.th.ASCII {
		lr = "left"
	}
	pairs := []string{"enter", "open"}
	switch m.in.Mode {
	case PickDir:
		pairs = append(pairs, "space", "select")
	case PickFile:
		pairs = []string{"enter", "open/select"}
	case Browse:
		pairs = append(pairs, "g", "download", "e", "edit")
	}
	pairs = append(pairs, lr, "up", "/", "filter")
	if m.in.Mkdir != nil {
		pairs = append(pairs, "n", "new folder")
	}
	if m.in.Mode == Browse {
		pairs = append(pairs, "q", "quit")
	} else {
		pairs = append(pairs, "esc", "cancel")
	}
	return view.Hint(m.th, w, pairs...)
}

func dateOf(e remote.Entry) string {
	if e.ModTime.IsZero() {
		return ""
	}
	return e.ModTime.Local().Format("2006-01-02 15:04")
}

func entryMeta(th theme.Theme, e remote.Entry) string {
	parts := []string{format.Size(e.Size)}
	if e.Mode != 0 {
		parts = append(parts, e.Mode.String())
	}
	if d := dateOf(e); d != "" {
		parts = append(parts, d)
	}
	return strings.Join(parts, " "+th.Glyphs.Sep+" ")
}

// sortEntries puts folders first, then sorts by name.
func sortEntries(es []remote.Entry) {
	sort.SliceStable(es, func(i, j int) bool {
		if es[i].IsDir != es[j].IsDir {
			return es[i].IsDir
		}
		return strings.ToLower(es[i].Name) < strings.ToLower(es[j].Name)
	})
}

// funcExec runs a Go function as a tea.ExecCommand, with the terminal released.
type funcExec struct{ run func() error }

func (f funcExec) Run() error        { return f.run() }
func (funcExec) SetStdin(io.Reader)  {}
func (funcExec) SetStdout(io.Writer) {}
func (funcExec) SetStderr(io.Writer) {}
