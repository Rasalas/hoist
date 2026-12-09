package tui

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/charmbracelet/bubbles/help"
	"github.com/charmbracelet/bubbles/key"
	"github.com/charmbracelet/bubbles/textinput"
	"github.com/charmbracelet/bubbles/viewport"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/rasalas/hoist/internal/remote"
	"github.com/rasalas/hoist/internal/ui/format"
	"github.com/rasalas/hoist/internal/ui/theme"
)

const (
	previewLimit = 64 << 10  // bytes fetched for a preview
	largeFile    = 512 << 10 // beyond this the preview says it is partial
)

// BrowseInput configures the remote browser.
type BrowseInput struct {
	Theme   theme.Theme
	Target  TargetInfo
	Start   string // remote directory to open
	Connect ConnectFunc
	// LocalPath maps a remote path to a suggested local download path.
	LocalPath func(remotePath string) string
	// Edit runs hoist edit for a file while the TUI is suspended; it returns a
	// one-line result for the footer.
	Edit func(c remote.Client, remotePath string) (string, error)
}

// BrowseOutcome is returned when the browser closes.
type BrowseOutcome struct {
	Client     remote.Client
	ConnectErr error
}

type node struct {
	entry remote.Entry
	depth int
}

type listedMsg struct {
	dir     string
	entries []remote.Entry
	err     error
}

type previewMsg struct {
	path      string
	data      []byte
	err       error
	truncated bool
}

type downloadedMsg struct {
	dest  string
	files int
	bytes int64
	err   error
}

type toastClearMsg struct{ id int }

type browseEditedMsg struct {
	path, note string
	err        error
}

// funcExec runs a Go function as a tea.ExecCommand, with the terminal released.
type funcExec struct{ run func() error }

func (f funcExec) Run() error        { return f.run() }
func (funcExec) SetStdin(io.Reader)  {}
func (funcExec) SetStdout(io.Writer) {}
func (funcExec) SetStderr(io.Writer) {}

type browseModel struct {
	in   BrowseInput
	ch   chrome
	help help.Model
	conn connector

	client   remote.Client
	children map[string][]remote.Entry
	expanded map[string]bool
	loading  map[string]bool
	visible  []node
	cursor   int
	offset   int

	focusPreview bool
	preview      viewport.Model
	previewPath  string
	previewMeta  string
	previewNote  string

	dl        textinput.Model
	dlOpen    bool
	dlConfirm string // destination awaiting overwrite confirmation
	dlTarget  remote.Entry
	toast     string
	toastID   int
	errLine   string
	connErr   error
	quitting  bool
}

// RunBrowse shows the remote browser.
func RunBrowse(in BrowseInput) (BrowseOutcome, error) {
	b := &Bridge{}
	m := &browseModel{
		in: in, ch: chrome{th: in.Theme}, help: theme.NewHelp(in.Theme),
		children: map[string][]remote.Entry{}, expanded: map[string]bool{}, loading: map[string]bool{},
		conn: newConnector(in.Theme, b, in.Connect),
	}
	m.preview = viewport.New(0, 0)
	m.dl = textinput.New()
	theme.ApplyTextInput(in.Theme, &m.dl)
	p := tea.NewProgram(m, tea.WithAltScreen(), tea.WithMouseCellMotion())
	b.Attach(p)
	final, err := p.Run()
	fm := final.(*browseModel)
	return BrowseOutcome{Client: fm.client, ConnectErr: fm.connErr}, err
}

func (m *browseModel) Init() tea.Cmd { return m.conn.start() }

func (m *browseModel) list(dir string) tea.Cmd {
	m.loading[dir] = true
	c := m.client
	return func() tea.Msg {
		es, err := c.List(dir)
		return listedMsg{dir: dir, entries: es, err: err}
	}
}

func (m *browseModel) loadPreview(e remote.Entry) tea.Cmd {
	c := m.client
	return func() tea.Msg {
		var buf bytes.Buffer
		err := c.Download(e.Path, &buf, previewLimit)
		return previewMsg{path: e.Path, data: buf.Bytes(), err: err, truncated: e.Size > previewLimit}
	}
}

func (m *browseModel) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	if ws, ok := msg.(tea.WindowSizeMsg); ok {
		m.ch.width, m.ch.height = ws.Width, ws.Height
		return m, nil
	}
	if cmd, handled := m.conn.update(msg); handled {
		return m, cmd
	}
	switch msg := msg.(type) {
	case connectedMsg:
		m.conn.busy = false
		if msg.err != nil {
			m.connErr = msg.err
			return m, tea.Quit
		}
		m.client = msg.client
		m.in.Target.Auth = msg.auth
		m.in.Target.Security = msg.client.Security()
		m.in.Target.Plaintext = msg.client.Plaintext()
		m.expanded[m.in.Start] = true
		return m, m.list(m.in.Start)
	case listedMsg:
		delete(m.loading, msg.dir)
		if msg.err != nil {
			m.errLine = fmt.Sprintf("list %s: %v", msg.dir, msg.err)
			delete(m.expanded, msg.dir)
		} else {
			sortEntries(msg.entries)
			m.children[msg.dir] = msg.entries
			m.errLine = ""
		}
		m.rebuild()
		return m, nil
	case previewMsg:
		m.setPreview(msg)
		return m, nil
	case browseEditedMsg:
		dir := path.Dir(msg.path)
		delete(m.children, dir)
		cmds := []tea.Cmd{m.list(dir)}
		if msg.err != nil {
			m.errLine = "edit: " + msg.err.Error()
		} else if msg.note != "" {
			m.errLine = ""
			m.toastID++
			m.toast = m.in.Theme.Glyphs.OK + " " + truncate(msg.note, max(12, m.ch.width-4))
			id := m.toastID
			cmds = append(cmds, tea.Tick(4*time.Second, func(time.Time) tea.Msg { return toastClearMsg{id} }))
		}
		if m.previewPath == msg.path {
			for _, n := range m.visible {
				if n.entry.Path == msg.path {
					cmds = append(cmds, m.loadPreview(n.entry))
				}
			}
		}
		return m, tea.Batch(cmds...)
	case downloadedMsg:
		if msg.err != nil {
			m.errLine = "download: " + msg.err.Error()
			return m, nil
		}
		m.toastID++
		head := fmt.Sprintf("%s Saved %d %s (%s) to ", m.in.Theme.Glyphs.OK, msg.files, pl(msg.files, "file"), format.Size(msg.bytes))
		m.toast = head + format.LeftTruncate(msg.dest, max(12, m.ch.width-2-lipgloss.Width(head)), m.in.Theme.Glyphs.Ellipsis)
		id := m.toastID
		return m, tea.Tick(4*time.Second, func(time.Time) tea.Msg { return toastClearMsg{id} })
	case toastClearMsg:
		if msg.id == m.toastID {
			m.toast = ""
		}
		return m, nil
	case tea.MouseMsg:
		if m.focusPreview {
			var cmd tea.Cmd
			m.preview, cmd = m.preview.Update(msg)
			return m, cmd
		}
		switch msg.Button {
		case tea.MouseButtonWheelUp:
			m.move(-1)
		case tea.MouseButtonWheelDown:
			m.move(1)
		}
		return m, nil
	case tea.KeyMsg:
		return m.key(msg)
	}
	return m, nil
}

func (m *browseModel) key(k tea.KeyMsg) (tea.Model, tea.Cmd) {
	s := k.String()
	if s == "ctrl+c" {
		return m, tea.Quit
	}
	if m.client == nil {
		if s == "q" {
			return m, tea.Quit
		}
		return m, nil
	}
	if m.dlConfirm != "" {
		switch s {
		case "y", "Y":
			dest := m.dlConfirm
			m.dlConfirm, m.dlOpen = "", false
			return m, m.download(dest)
		default:
			// Back to the path input so another destination can be typed.
			m.dlConfirm = ""
			return m, m.dl.Focus()
		}
	}
	if m.dlOpen {
		switch s {
		case "esc":
			m.dlOpen = false
			m.dl.Blur()
			return m, nil
		case "enter":
			dest := expandHome(strings.TrimSpace(m.dl.Value()))
			if dest == "" {
				return m, nil
			}
			m.dl.Blur()
			if _, err := os.Stat(dest); err == nil {
				m.dlConfirm = dest
				return m, nil
			}
			m.dlOpen = false
			return m, m.download(dest)
		}
		var cmd tea.Cmd
		m.dl, cmd = m.dl.Update(k)
		return m, cmd
	}

	wide := m.ch.width >= wideWidth
	if m.focusPreview {
		switch s {
		case "q":
			return m, tea.Quit
		case "tab", "esc", "h", "left":
			m.focusPreview = false
			return m, nil
		case "g":
			return m, m.openDownload()
		case "e":
			return m, m.edit()
		}
		var cmd tea.Cmd
		m.preview, cmd = m.preview.Update(k)
		return m, cmd
	}
	switch s {
	case "q", "esc":
		return m, tea.Quit
	case "j", "down":
		m.move(1)
	case "k", "up":
		m.move(-1)
	case "pgdown":
		m.move(10)
	case "pgup":
		m.move(-10)
	case "home":
		m.cursor = 0
	case "end", "G":
		m.cursor = max(0, len(m.visible)-1)
	case "?":
		m.help.ShowAll = !m.help.ShowAll
	case "tab":
		if m.previewPath != "" {
			m.focusPreview = true
		}
	case "enter", "l", "right":
		n, ok := m.current()
		if !ok {
			break
		}
		if n.entry.IsDir {
			if m.expanded[n.entry.Path] {
				delete(m.expanded, n.entry.Path)
				m.rebuild()
				break
			}
			m.expanded[n.entry.Path] = true
			if _, loaded := m.children[n.entry.Path]; !loaded {
				return m, m.list(n.entry.Path)
			}
			m.rebuild()
			break
		}
		m.previewPath = n.entry.Path
		m.previewNote = "loading " + m.in.Theme.Glyphs.Ellipsis
		m.preview.SetContent("")
		m.previewMeta = entryMeta(n.entry)
		if !wide {
			m.focusPreview = true
		}
		return m, m.loadPreview(n.entry)
	case "h", "left":
		n, ok := m.current()
		if !ok {
			break
		}
		if n.entry.IsDir && m.expanded[n.entry.Path] {
			delete(m.expanded, n.entry.Path)
			m.rebuild()
			break
		}
		parent := path.Dir(n.entry.Path)
		for i, v := range m.visible {
			if v.entry.Path == parent {
				m.cursor = i
				break
			}
		}
	case "g":
		return m, m.openDownload()
	case "e":
		return m, m.edit()
	case "R":
		dir := m.in.Start
		if n, ok := m.current(); ok {
			dir = path.Dir(n.entry.Path)
			if n.entry.IsDir && m.expanded[n.entry.Path] {
				dir = n.entry.Path
			}
		}
		delete(m.children, dir)
		return m, m.list(dir)
	}
	return m, nil
}

// edit suspends the TUI and runs the edit flow for the file under the cursor
// (or in the preview).
func (m *browseModel) edit() tea.Cmd {
	if m.in.Edit == nil {
		return nil
	}
	p := m.previewPath
	if !m.focusPreview {
		n, ok := m.current()
		if !ok || n.entry.IsDir {
			m.errLine = "e edits a file; move the cursor to one"
			return nil
		}
		p = n.entry.Path
	}
	if p == "" {
		return nil
	}
	var note string
	c, edit := m.client, m.in.Edit
	return tea.Exec(funcExec{func() (err error) {
		note, err = edit(c, p)
		return err
	}}, func(err error) tea.Msg { return browseEditedMsg{path: p, note: note, err: err} })
}

func (m *browseModel) move(d int) {
	m.cursor = max(0, min(len(m.visible)-1, m.cursor+d))
}

func (m *browseModel) current() (node, bool) {
	if m.cursor < 0 || m.cursor >= len(m.visible) {
		return node{}, false
	}
	return m.visible[m.cursor], true
}

// rebuild flattens the expanded tree into visible rows.
func (m *browseModel) rebuild() {
	var cur string
	if n, ok := m.current(); ok {
		cur = n.entry.Path
	}
	m.visible = m.visible[:0]
	var walk func(dir string, depth int)
	walk = func(dir string, depth int) {
		for _, e := range m.children[dir] {
			m.visible = append(m.visible, node{entry: e, depth: depth})
			if e.IsDir && m.expanded[e.Path] {
				walk(e.Path, depth+1)
			}
		}
	}
	walk(m.in.Start, 0)
	m.cursor = 0
	for i, n := range m.visible {
		if n.entry.Path == cur {
			m.cursor = i
			break
		}
	}
}

func (m *browseModel) setPreview(msg previewMsg) {
	if msg.path != m.previewPath {
		return
	}
	m.previewNote = ""
	if msg.err != nil {
		m.previewNote = "Preview failed: " + msg.err.Error()
		m.preview.SetContent("")
		return
	}
	if isBinary(msg.data) {
		m.previewNote = "Binary file — press g to download"
		m.preview.SetContent("")
		return
	}
	if msg.truncated {
		m.previewNote = fmt.Sprintf("Showing first %s — press g to download the full file", format.Size(previewLimit))
	}
	text := strings.ReplaceAll(string(msg.data), "\r\n", "\n")
	text = strings.ReplaceAll(text, "\t", "    ")
	lines := strings.Split(strings.TrimSuffix(text, "\n"), "\n")
	st := m.in.Theme.Styles
	var b strings.Builder
	for i, l := range lines {
		fmt.Fprintf(&b, "%s %s %s\n", st.LineNumber.Render(fmt.Sprint(i+1)), st.PaneDivider.Render(m.in.Theme.Glyphs.VSplit), l)
	}
	m.preview.SetContent(b.String())
	m.preview.GotoTop()
}

func isBinary(b []byte) bool {
	if bytes.IndexByte(b, 0) >= 0 {
		return true
	}
	// A cut-off multi-byte rune at the end is fine.
	check := b
	if len(check) > 4 {
		check = check[:len(check)-4]
	}
	return !utf8.Valid(check)
}

func entryMeta(e remote.Entry) string {
	parts := []string{format.Size(e.Size)}
	if e.Mode != 0 {
		parts = append(parts, e.Mode.String())
	}
	if !e.ModTime.IsZero() {
		parts = append(parts, e.ModTime.Local().Format("2006-01-02 15:04"))
	}
	return strings.Join(parts, " · ")
}

func (m *browseModel) openDownload() tea.Cmd {
	n, ok := m.current()
	if m.focusPreview && m.previewPath != "" {
		for _, v := range m.visible {
			if v.entry.Path == m.previewPath {
				n, ok = v, true
			}
		}
	}
	if !ok {
		return nil
	}
	def := filepath.Join(".", path.Base(n.entry.Path))
	if m.in.LocalPath != nil {
		if p := m.in.LocalPath(n.entry.Path); p != "" {
			def = p
		}
	}
	m.dl.SetValue(def)
	m.dl.CursorEnd()
	m.dlOpen = true
	m.dlTarget = n.entry
	return m.dl.Focus()
}

// download copies the selected file, or a directory recursively, to dest.
func (m *browseModel) download(dest string) tea.Cmd {
	c, e := m.client, m.dlTarget
	return func() tea.Msg {
		files, total := 0, int64(0)
		var get func(e remote.Entry, dest string) error
		get = func(e remote.Entry, dest string) error {
			if e.IsDir {
				if err := os.MkdirAll(dest, 0o755); err != nil {
					return err
				}
				es, err := c.List(e.Path)
				if err != nil {
					return err
				}
				for _, child := range es {
					if err := get(child, filepath.Join(dest, child.Name)); err != nil {
						return err
					}
				}
				return nil
			}
			if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
				return err
			}
			tmp := dest + ".hoist-download"
			f, err := os.Create(tmp)
			if err != nil {
				return err
			}
			cw := &countWriter{w: f}
			err = c.Download(e.Path, cw, 0)
			if cerr := f.Close(); err == nil {
				err = cerr
			}
			if err != nil {
				_ = os.Remove(tmp)
				return fmt.Errorf("%s: %w", e.Path, err)
			}
			files++
			total += cw.n
			return os.Rename(tmp, dest)
		}
		err := get(e, dest)
		return downloadedMsg{dest: dest, files: files, bytes: total, err: err}
	}
}

type countWriter struct {
	w interface{ Write([]byte) (int, error) }
	n int64
}

func (c *countWriter) Write(p []byte) (int, error) {
	n, err := c.w.Write(p)
	c.n += int64(n)
	return n, err
}

func expandHome(p string) string {
	if p == "~" || strings.HasPrefix(p, "~/") {
		if home, err := os.UserHomeDir(); err == nil {
			return filepath.Join(home, p[1:])
		}
	}
	return p
}

func sortEntries(es []remote.Entry) {
	sort.SliceStable(es, func(i, j int) bool {
		if es[i].IsDir != es[j].IsDir {
			return es[i].IsDir
		}
		return strings.ToLower(es[i].Name) < strings.ToLower(es[j].Name)
	})
}

// ---- view ----

func (m *browseModel) View() string {
	if m.ch.width == 0 {
		return ""
	}
	if m.ch.tooSmall() {
		return m.ch.tooSmallView()
	}
	th := m.in.Theme
	st := th.Styles
	wide := m.ch.width >= wideWidth
	meta := "target: " + m.in.Target.Name
	if m.client != nil {
		meta += " " + th.Glyphs.Sep + " connected"
	}
	cur := m.in.Start
	if n, ok := m.current(); ok {
		cur = n.entry.Path
	}
	second := "path: " + cur + "   auth: " + m.in.Target.Auth
	if m.in.Target.Security != "" {
		second += "   " + m.in.Target.Security
	}
	top := []string{m.ch.appBar("browse", meta), m.ch.rule(), m.ch.banner(m.in.Target, second), m.ch.rule()}
	for _, n := range m.conn.notices {
		top = append(top, m.ch.notice(st.NoticeWarning, th.Glyphs.Warn+" "+n))
	}
	if m.errLine != "" {
		top = append(top, m.ch.notice(st.CardError, th.Glyphs.Fail+" "+m.errLine))
	}
	foot := []string{m.ch.rule(), m.footerLine(wide)}
	if m.dlOpen || m.dlConfirm != "" {
		foot = append([]string{m.downloadBar()}, foot...)
	}
	bodyH := m.ch.height - lipgloss.Height(strings.Join(top, "\n")) - lipgloss.Height(strings.Join(foot, "\n"))

	var body string
	switch {
	case m.conn.modalOpen():
		body = m.ch.overlay(m.conn.modalView(m.in.Target, m.ch.width, bodyH), bodyH)
	case m.client == nil:
		body = "\n  " + m.conn.spin.View() + " Connecting to " + m.in.Target.Host + " " + th.Glyphs.Ellipsis
	case wide:
		treeW := m.ch.width * 42 / 100
		prevW := m.ch.width - treeW - 1
		left := fit(m.treePane(treeW, bodyH), bodyH)
		right := fit(m.previewPane(prevW, bodyH), bodyH)
		divider := strings.TrimSuffix(strings.Repeat(st.PaneDivider.Render(th.Glyphs.VSplit)+"\n", bodyH), "\n")
		body = lipgloss.JoinHorizontal(lipgloss.Top, lipgloss.NewStyle().Width(treeW).Render(left), divider, right)
	case m.focusPreview:
		body = m.previewPane(m.ch.width, bodyH)
	default:
		body = m.treePane(m.ch.width, bodyH)
	}
	return strings.Join(append(append(top, fit(body, bodyH)), foot...), "\n")
}

func (m *browseModel) paneHeader(label string, focused bool, width int, extra string) string {
	st := m.in.Theme.Styles
	h := st.PaneHeader
	if focused {
		h = st.PaneHeaderFocused
		label += "  [focused]"
	}
	line := " " + h.Render(label)
	if extra != "" {
		line += "  " + st.TextMuted.Render(truncate(extra, width-lipgloss.Width(line)-3))
	}
	return line + "\n " + st.Divider.Render(strings.Repeat(m.in.Theme.Glyphs.Rule, max(0, width-2)))
}

func (m *browseModel) treePane(w, h int) string {
	th := m.in.Theme
	st, g := th.Styles, th.Glyphs
	wide := m.ch.width >= wideWidth
	var head string
	if wide {
		head = m.paneHeader("REMOTE TREE", !m.focusPreview, w, "")
	} else {
		head = " " + st.PaneHeaderFocused.Render("[Tree]") + "  " + st.PaneHeader.Render("Preview") + "\n " + st.Divider.Render(strings.Repeat(g.Rule, max(0, w-2)))
	}
	rows := h - 2
	if rows <= 0 {
		return head
	}
	if m.cursor < m.offset {
		m.offset = m.cursor
	}
	if m.cursor >= m.offset+rows {
		m.offset = m.cursor - rows + 1
	}
	var lines []string
	if len(m.visible) == 0 {
		msg := "(empty)"
		if m.loading[m.in.Start] {
			msg = m.conn.spin.View() + " loading"
		}
		lines = append(lines, "  "+st.TextMuted.Render(msg))
	}
	sizeW := 9
	dateW := 0
	if !wide && w >= 70 {
		dateW = 13
	}
	for i := m.offset; i < len(m.visible) && i < m.offset+rows; i++ {
		n := m.visible[i]
		sel := i == m.cursor
		gutter := "  "
		if sel {
			gutter = st.TextPrimary.Render(g.Cursor) + " "
		}
		indent := strings.Repeat("  ", n.depth)
		icon := "  "
		name := n.entry.Name
		nameStyle := st.PathBase
		right := st.FileSize.Render(format.Size(n.entry.Size))
		if n.entry.IsDir {
			icon = st.TextMuted.Render(g.FolderClosed) + " "
			if m.expanded[n.entry.Path] {
				icon = st.TextPrimary.Render(g.FolderOpen) + " "
			}
			if m.loading[n.entry.Path] {
				icon = m.conn.spin.View() + " "
			}
			name += "/"
			nameStyle = st.TextPrimary
			right = st.FileSize.Render("dir")
		}
		if sel {
			nameStyle = nameStyle.Bold(true)
		}
		date := ""
		if dateW > 0 && !n.entry.IsDir && !n.entry.ModTime.IsZero() {
			date = "  " + st.TextMuted.Render(n.entry.ModTime.Local().Format("01-02 15:04"))
		} else if dateW > 0 {
			date = strings.Repeat(" ", dateW)
		}
		nameW := w - 2 - lipgloss.Width(indent) - 2 - sizeW - dateW - 2
		label := nameStyle.Render(truncate(name, nameW))
		pad := strings.Repeat(" ", max(1, nameW-lipgloss.Width(truncate(name, nameW))))
		lines = append(lines, gutter+indent+icon+label+pad+right+date)
	}
	return head + "\n" + strings.Join(lines, "\n")
}

func (m *browseModel) previewPane(w, h int) string {
	th := m.in.Theme
	st, g := th.Styles, th.Glyphs
	wide := m.ch.width >= wideWidth
	name := path.Base(m.previewPath)
	var head string
	if wide {
		label := "PREVIEW"
		if m.previewPath != "" {
			label += "  " + name
		}
		head = m.paneHeader(label, m.focusPreview, w, m.previewMeta)
	} else {
		head = " " + st.PaneHeader.Render("Tree") + "  " + st.PaneHeaderFocused.Render("[Preview]") + "  " + st.TextMuted.Render(truncate(name+"  "+m.previewMeta, w-22)) +
			"\n " + st.Divider.Render(strings.Repeat(g.Rule, max(0, w-2)))
	}
	if m.previewPath == "" {
		return head + "\n\n  " + st.TextMuted.Render("Select a file and press enter to preview it.")
	}
	vh := h - 2
	if m.previewNote != "" {
		head += "\n" + st.NoticeWarning.Width(w).Render(truncate(m.previewNote, w-4))
		vh--
	}
	m.preview.Width, m.preview.Height = w-1, max(1, vh)
	return head + "\n" + m.preview.View()
}

func (m *browseModel) downloadBar() string {
	st := m.in.Theme.Styles
	if m.dlConfirm != "" {
		return st.NoticeWarning.Width(m.ch.width).Render(fmt.Sprintf("%s %s exists. Overwrite? [y/N]", m.in.Theme.Glyphs.Warn, format.LeftTruncate(m.dlConfirm, m.ch.width-30, m.in.Theme.Glyphs.Ellipsis)))
	}
	return " " + st.TextPrimary.Render(m.in.Theme.Glyphs.Down+" Download to:") + " " + m.dl.View()
}

func (m *browseModel) footerLine(wide bool) string {
	b := func(k, d string) key.Binding { return key.NewBinding(key.WithKeys(k), key.WithHelp(k, d)) }
	var keys []key.Binding
	switch {
	case m.dlOpen:
		keys = []key.Binding{b("enter", "save"), b("esc", "cancel")}
	case m.focusPreview && !wide:
		keys = []key.Binding{b("j/k", "scroll"), b("pgup/pgdn", "page"), b("g", "download"), b("e", "edit"), b("esc/h", "back to tree"), b("q", "quit")}
	case m.focusPreview:
		keys = []key.Binding{b("j/k", "scroll"), b("tab", "tree"), b("g", "download"), b("e", "edit"), b("q", "quit")}
	default:
		keys = []key.Binding{b("j/k", "move"), b("enter/l", "open"), b("h", "collapse"), b("tab", "preview"), b("g", "download"), b("e", "edit"), b("R", "refresh"), b("q", "quit")}
	}
	if m.in.Edit == nil {
		keys = slices.DeleteFunc(keys, func(k key.Binding) bool { return k.Help().Key == "e" })
	}
	if m.toast != "" {
		return " " + m.in.Theme.Styles.TextSuccess.Render(m.toast)
	}
	return m.ch.footer(m.help, keys, "")
}
