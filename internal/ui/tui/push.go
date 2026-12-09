package tui

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/charmbracelet/bubbles/help"
	"github.com/charmbracelet/bubbles/key"
	"github.com/charmbracelet/bubbles/progress"
	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/rasalas/hoist/internal/deploy"
	"github.com/rasalas/hoist/internal/gitdiff"
	"github.com/rasalas/hoist/internal/remote"
	"github.com/rasalas/hoist/internal/ui/format"
	"github.com/rasalas/hoist/internal/ui/theme"
)

// PushInput is everything the push screens need.
type PushInput struct {
	Theme        theme.Theme
	Target       TargetInfo
	RangeLabel   string // shown in the app bar, e.g. "origin/main..HEAD (4 commits)"
	Uploads      []deploy.Item
	Deletes      []deploy.Item
	DeletesArmed bool // --delete was passed
	DirtyNotice  string
	Temp         bool
	Connect      ConnectFunc
}

// PushOutcome is the result after the TUI exits.
type PushOutcome struct {
	Results    []deploy.Result
	Aborted    bool // user quit before or during the transfer
	ConnectErr error
	Client     remote.Client // caller closes it
	Took       time.Duration
}

type phase int

const (
	phaseReview phase = iota
	phaseGate
	phaseConnecting
	phaseProgress
	phaseSummary
)

type row struct {
	item     deploy.Item
	selected bool
}

type runEventMsg deploy.Event
type runDoneMsg []deploy.Result

type pushModel struct {
	in    PushInput
	ch    chrome
	help  help.Model
	phase phase
	conn  connector

	rows     []row // uploads followed by deletes
	nUploads int
	cursor   int
	armed    bool

	hostInput textinput.Model // LIVE gate
	dockOK    bool            // STAGING dock: focus on Upload

	client   remote.Client
	auth     string
	items    []deploy.Item
	status   []deploy.Status
	sent     []int64
	took     []time.Duration
	errs     []error
	start    time.Time
	cancel   context.CancelFunc
	aborting bool
	bar      progress.Model

	results     []deploy.Result
	showDone    bool
	quitNow     bool
	aborted     bool
	connectErr  error
	logOffset   int
	sumCursor   int
	retryOffset int // index in items where the current run started
}

// RunPush shows the push flow and returns once the user leaves.
func RunPush(in PushInput) (PushOutcome, error) {
	b := &Bridge{}
	m := newPushModel(in, b)
	p := tea.NewProgram(m, tea.WithAltScreen())
	b.Attach(p)
	final, err := p.Run()
	if err != nil {
		return PushOutcome{}, err
	}
	fm := final.(*pushModel)
	out := PushOutcome{Results: fm.results, Aborted: fm.aborted, ConnectErr: fm.connectErr, Client: fm.client}
	if !fm.start.IsZero() {
		out.Took = time.Since(fm.start)
	}
	return out, nil
}

func newPushModel(in PushInput, b *Bridge) *pushModel {
	m := &pushModel{in: in, ch: chrome{th: in.Theme}, help: theme.NewHelp(in.Theme), armed: in.DeletesArmed}
	for _, it := range in.Uploads {
		m.rows = append(m.rows, row{item: it, selected: true})
	}
	m.nUploads = len(in.Uploads)
	for _, it := range in.Deletes {
		m.rows = append(m.rows, row{item: it, selected: in.DeletesArmed})
	}
	m.hostInput = textinput.New()
	theme.ApplyTextInput(in.Theme, &m.hostInput)
	m.hostInput.Placeholder = in.Target.Host
	m.conn = newConnector(in.Theme, b, in.Connect)
	m.bar = theme.NewProgress(in.Theme, 40)
	return m
}

func (m *pushModel) Init() tea.Cmd { return nil }

// selection returns the items that will run: chosen uploads, then armed deletes.
func (m *pushModel) selection() (ups, dels []deploy.Item) {
	for i, r := range m.rows {
		if !r.selected {
			continue
		}
		if i < m.nUploads {
			ups = append(ups, r.item)
		} else if m.armed {
			dels = append(dels, r.item)
		}
	}
	return
}

func (m *pushModel) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	if ws, ok := msg.(tea.WindowSizeMsg); ok {
		m.ch.width, m.ch.height = ws.Width, ws.Height
		m.bar.Width = max(10, ws.Width-36)
		return m, nil
	}
	if cmd, handled := m.conn.update(msg); handled {
		return m, cmd
	}
	switch msg := msg.(type) {
	case connectedMsg:
		m.conn.busy = false
		if msg.err != nil {
			m.connectErr = msg.err
			m.aborted = isCancel(msg.err)
			return m, tea.Quit
		}
		m.client, m.auth = msg.client, msg.auth
		m.in.Target.Auth = msg.auth
		m.in.Target.Security = msg.client.Security()
		m.in.Target.Plaintext = msg.client.Plaintext()
		ups, dels := m.selection()
		return m, m.startRun(append(ups, dels...))
	case runEventMsg:
		m.onEvent(deploy.Event(msg))
		return m, nil
	case runDoneMsg:
		m.mergeResults(msg)
		m.phase = phaseSummary
		m.cancel = nil
		if m.aborting {
			m.aborted = true
		}
		return m, nil
	case progress.FrameMsg:
		pm, cmd := m.bar.Update(msg)
		m.bar = pm.(progress.Model)
		return m, cmd
	case tea.KeyMsg:
		return m.key(msg)
	}
	return m, nil
}

func isCancel(err error) bool {
	return err != nil && strings.Contains(err.Error(), ErrCancelled.Error())
}

func (m *pushModel) key(k tea.KeyMsg) (tea.Model, tea.Cmd) {
	s := k.String()
	switch m.phase {
	case phaseReview:
		switch s {
		case "q", "esc", "ctrl+c":
			m.aborted = true
			return m, tea.Quit
		case "j", "down":
			m.cursor = min(len(m.rows)-1, m.cursor+1)
		case "k", "up":
			m.cursor = max(0, m.cursor-1)
		case "g", "home":
			m.cursor = 0
		case "G", "end":
			m.cursor = len(m.rows) - 1
		case "pgdown":
			m.cursor = min(len(m.rows)-1, m.cursor+10)
		case "pgup":
			m.cursor = max(0, m.cursor-10)
		case " ":
			if len(m.rows) == 0 {
				break
			}
			if m.cursor >= m.nUploads && !m.armed {
				m.armed = true
			}
			m.rows[m.cursor].selected = !m.rows[m.cursor].selected
		case "a":
			all := true
			for i := 0; i < m.nUploads; i++ {
				all = all && m.rows[i].selected
			}
			for i := 0; i < m.nUploads; i++ {
				m.rows[i].selected = !all
			}
		case "d":
			if len(m.rows) > m.nUploads {
				m.armed = !m.armed
				for i := m.nUploads; i < len(m.rows); i++ {
					m.rows[i].selected = m.armed
				}
				if m.armed {
					m.cursor = m.nUploads
				}
			}
		case "?":
			m.help.ShowAll = !m.help.ShowAll
		case "enter":
			ups, dels := m.selection()
			if len(ups)+len(dels) == 0 {
				break
			}
			m.phase = phaseGate
			m.dockOK = false
			if m.in.Target.Live {
				m.hostInput.SetValue("")
				return m, m.hostInput.Focus()
			}
		}
		return m, nil
	case phaseGate:
		if m.in.Target.Live {
			switch s {
			case "esc", "ctrl+c":
				m.phase = phaseReview
				m.hostInput.Blur()
				return m, nil
			case "enter":
				if hostOK(m.hostInput.Value(), m.in.Target.Host) {
					m.hostInput.Blur()
					return m, m.beginConnect()
				}
				return m, nil
			}
			var cmd tea.Cmd
			m.hostInput, cmd = m.hostInput.Update(k)
			return m, cmd
		}
		switch s {
		case "esc", "q", "ctrl+c":
			m.phase = phaseReview
		case "tab", "shift+tab", "left", "right", "h", "l":
			m.dockOK = !m.dockOK
		case "enter":
			if !m.dockOK {
				m.phase = phaseReview
				return m, nil
			}
			return m, m.beginConnect()
		}
		return m, nil
	case phaseConnecting:
		if s == "ctrl+c" {
			m.aborted = true
			return m, tea.Quit
		}
	case phaseProgress:
		if s == "ctrl+c" {
			if m.aborting {
				m.aborted = true
				return m, tea.Quit
			}
			m.aborting = true
			if m.cancel != nil {
				m.cancel()
			}
		}
	case phaseSummary:
		switch s {
		case "q", "enter", "esc", "ctrl+c":
			return m, tea.Quit
		case "l":
			m.showDone = !m.showDone
		case "j", "down":
			m.sumCursor++
		case "k", "up":
			m.sumCursor = max(0, m.sumCursor-1)
		case "r":
			var failed []deploy.Item
			for _, r := range m.results {
				if r.Status == deploy.Failed || r.Status == deploy.Skipped {
					failed = append(failed, r.Item)
				}
			}
			if len(failed) > 0 && m.client != nil {
				m.aborting = false
				return m, m.startRun(failed)
			}
		}
	}
	return m, nil
}

func hostOK(typed, host string) bool {
	return strings.EqualFold(strings.TrimSpace(typed), host)
}

func (m *pushModel) beginConnect() tea.Cmd {
	m.phase = phaseConnecting
	return m.conn.start()
}

// startRun launches deploy.Run in the background, streaming events into the program.
func (m *pushModel) startRun(items []deploy.Item) tea.Cmd {
	m.phase = phaseProgress
	m.retryOffset = len(m.items)
	if len(m.results) == 0 {
		m.retryOffset = 0
		m.items = nil
	}
	if m.retryOffset == 0 {
		m.items = items
		m.status = make([]deploy.Status, len(items))
		m.sent = make([]int64, len(items))
		m.took = make([]time.Duration, len(items))
		m.errs = make([]error, len(items))
	} else {
		m.items = append(m.items, items...)
		m.status = append(m.status, make([]deploy.Status, len(items))...)
		m.sent = append(m.sent, make([]int64, len(items))...)
		m.took = append(m.took, make([]time.Duration, len(items))...)
		m.errs = append(m.errs, make([]error, len(items))...)
	}
	if m.start.IsZero() {
		m.start = time.Now()
	}
	ctx, cancel := context.WithCancel(context.Background())
	m.cancel = cancel
	client, temp, p, off := m.client, m.in.Temp, m.conn.bridge.p, m.retryOffset
	return func() tea.Msg {
		rs := deploy.Run(ctx, client, items, temp, func(e deploy.Event) {
			e.Index += off
			p.Send(runEventMsg(e))
		})
		cancel()
		return runDoneMsg(rs)
	}
}

func (m *pushModel) onEvent(e deploy.Event) {
	if e.Index >= len(m.status) {
		return
	}
	m.status[e.Index] = e.Status
	if e.Item.Op == deploy.Upload {
		m.sent[e.Index] = e.Bytes
	}
	if e.Status == deploy.Done || e.Status == deploy.Failed {
		m.took[e.Index] = e.Took
		m.errs[e.Index] = e.Err
	}
}

// mergeResults replaces earlier failed results with those of a retry.
func (m *pushModel) mergeResults(rs []deploy.Result) {
	if m.retryOffset == 0 {
		m.results = rs
		return
	}
	retried := map[string]deploy.Result{}
	for _, r := range rs {
		retried[r.Item.Op.String()+r.Item.Remote] = r
	}
	for i, r := range m.results {
		if nr, ok := retried[r.Item.Op.String()+r.Item.Remote]; ok {
			m.results[i] = nr
		}
	}
}

// ---- view ----

func (m *pushModel) View() string {
	if m.ch.width == 0 {
		return ""
	}
	if m.ch.tooSmall() {
		return m.ch.tooSmallView()
	}
	wide := m.ch.width >= wideWidth
	screen := map[phase]string{phaseReview: "push", phaseGate: "push", phaseConnecting: "push " + m.in.Theme.Glyphs.Sep + " connecting",
		phaseProgress: "push " + m.in.Theme.Glyphs.Sep + " uploading", phaseSummary: "push " + m.in.Theme.Glyphs.Sep + " " + m.summaryWord()}[m.phase]

	top := []string{
		m.ch.appBar(screen, m.in.RangeLabel),
		m.ch.rule(),
		m.ch.banner(m.in.Target, bannerMeta(m.in.Target, wide)),
		m.ch.rule(),
	}
	st := m.in.Theme.Styles
	if m.in.DirtyNotice != "" && m.phase <= phaseGate {
		top = append(top, m.ch.notice(st.NoticeWarning, m.in.Theme.Glyphs.Warn+" "+m.in.DirtyNotice))
	}
	for _, n := range m.conn.notices {
		top = append(top, m.ch.notice(st.NoticeWarning, m.in.Theme.Glyphs.Warn+" "+n))
	}

	var dock string
	keys, status := m.footerKeys()
	if m.phase == phaseReview || (m.phase == phaseGate && !m.in.Target.Live) {
		dock = m.dockView()
	}
	foot := []string{m.ch.rule(), m.ch.footer(m.help, keys, status)}
	if m.help.ShowAll && m.phase == phaseReview {
		foot = append([]string{m.fullHelp()}, foot...)
	}

	bodyH := m.ch.height - lipgloss.Height(strings.Join(top, "\n")) - lipgloss.Height(strings.Join(foot, "\n"))
	if dock != "" {
		bodyH -= lipgloss.Height(dock)
	}
	var body string
	switch {
	case m.conn.modalOpen():
		body = m.ch.overlay(m.conn.modalView(m.in.Target, m.ch.width, bodyH), bodyH)
	case m.phase == phaseGate && m.in.Target.Live:
		body = m.ch.overlay(m.liveModal(), bodyH)
	case m.phase == phaseConnecting:
		body = fit("\n  "+m.conn.spin.View()+" Connecting to "+m.in.Target.Host+" "+m.in.Theme.Glyphs.Ellipsis, bodyH)
	case m.phase == phaseProgress:
		body = m.progressView(bodyH)
	case m.phase == phaseSummary:
		body = m.summaryView(bodyH)
	default:
		body = m.reviewView(bodyH)
	}
	parts := append(top, fit(body, bodyH))
	if dock != "" {
		parts = append(parts, dock)
	}
	return strings.Join(append(parts, foot...), "\n")
}

func (m *pushModel) summaryWord() string {
	if m.aborted || m.aborting {
		return "aborted"
	}
	if s := deploy.Summarize(m.results); s.Failed > 0 {
		return "failed"
	}
	return "complete"
}

func (m *pushModel) footerKeys() ([]key.Binding, string) {
	b := func(k, d string) key.Binding { return key.NewBinding(key.WithKeys(k), key.WithHelp(k, d)) }
	switch {
	case m.conn.modalOpen():
		return []key.Binding{b("enter", "confirm"), b("tab", "toggle"), b("esc", "cancel")}, ""
	case m.phase == phaseGate && m.in.Target.Live:
		return []key.Binding{b("type", "exact hostname to unlock"), b("enter", "submit"), b("esc", "cancel")}, ""
	case m.phase == phaseGate:
		return []key.Binding{b("tab", "switch"), b("enter", "choose"), b("esc", "back")}, ""
	case m.phase == phaseConnecting:
		return []key.Binding{b("ctrl+c", "quit")}, "connecting"
	case m.phase == phaseProgress:
		done := 0
		for _, s := range m.status {
			if s == deploy.Done || s == deploy.Failed {
				done++
			}
		}
		st := fmt.Sprintf("uploading %d/%d", done, len(m.items))
		if m.aborting {
			return []key.Binding{b("ctrl+c", "kill immediately")}, "aborting after current file " + m.in.Theme.Glyphs.Ellipsis
		}
		return []key.Binding{b("ctrl+c", "abort after current file (2x to force)")}, st
	case m.phase == phaseSummary:
		code := "exit: 0"
		s := deploy.Summarize(m.results)
		if !s.OK() {
			code = "exit: 1"
		}
		ks := []key.Binding{b("enter", "exit"), b("l", "toggle succeeded")}
		if s.Failed+s.Skipped > 0 {
			ks = append([]key.Binding{b("r", fmt.Sprintf("retry %d failed", s.Failed+s.Skipped))}, ks...)
		}
		return ks, code
	}
	return []key.Binding{b("enter", "confirm"), b("space", "toggle"), b("a", "all/none"), b("d", "deletes "+m.armedWord()), b("?", "help"), b("q", "quit")}, ""
}

func (m *pushModel) armedWord() string {
	if m.armed {
		return "(ARMED)"
	}
	return "(off)"
}

func (m *pushModel) fullHelp() string {
	st := m.in.Theme.Styles
	lines := []string{
		st.SectionHeader.Render(" Navigation") + "  " + st.FooterKey.Render("j/k") + " move  " + st.FooterKey.Render("g/G") + " top/bottom  " + st.FooterKey.Render("pgup/pgdn") + " page",
		st.SectionHeader.Render(" Selection ") + "  " + st.FooterKey.Render("space") + " toggle file  " + st.FooterKey.Render("a") + " all uploads  " + st.FooterKey.Render("d") + " arm/disarm remote deletes",
		st.SectionHeader.Render(" Actions   ") + "  " + st.FooterKey.Render("enter") + " confirm gate  " + st.FooterKey.Render("q") + " quit without uploading",
	}
	return strings.Join(lines, "\n")
}

func (m *pushModel) reviewView(h int) string {
	th := m.in.Theme
	st, g := th.Styles, th.Glyphs
	w := m.ch.width
	ups, dels := m.selection()
	var bytes int64
	for _, it := range ups {
		bytes += it.Size
	}
	delBox := "[ ] Remote deletes"
	if m.armed {
		delBox = st.DiffDelete.Render("[" + g.Checked + "] Remote deletes ARMED")
	}
	var lines []string
	cursorLine := 0
	head := fmt.Sprintf("  %s   %d of %d selected %s %s", st.SectionHeader.Render("FILES TO UPLOAD"), len(ups), m.nUploads, g.Sep, format.Size(bytes))
	if n := len(m.rows) - m.nUploads; n > 0 {
		right := fmt.Sprintf("%s (%d)  ", delBox, n)
		head += strings.Repeat(" ", max(2, w-lipgloss.Width(head)-lipgloss.Width(right))) + right
	}
	lines = append(lines, head, "  "+st.Divider.Render(strings.Repeat(g.Rule, max(0, w-4))))
	pathW := max(10, w-2-2-3-2-1-2-9-4)
	for i, r := range m.rows {
		if i == m.nUploads {
			lines = append(lines, "")
			if m.armed {
				lines = append(lines, "  "+st.DiffDelete.Render(fmt.Sprintf("REMOTE DELETES   ARMED %s %d selected", g.Sep, len(dels))))
			} else {
				lines = append(lines, "  "+st.SectionHeader.Render("EXCLUDED REMOTE DELETES")+st.TextMuted.Render("   (off by default — press d to opt in)"))
			}
		}
		if i == m.cursor {
			cursorLine = len(lines)
		}
		lines = append(lines, m.reviewRow(i, r, pathW))
	}
	if len(m.rows) == 0 {
		lines = append(lines, "  Nothing to hoist.")
	}
	return window(lines, cursorLine, h)
}

func (m *pushModel) reviewRow(i int, r row, pathW int) string {
	th := m.in.Theme
	st, g := th.Styles, th.Glyphs
	gutter := "  "
	if i == m.cursor {
		gutter = st.TextPrimary.Render(g.Cursor) + " "
	}
	isDel := i >= m.nUploads
	on := r.selected && (!isDel || m.armed)
	box := "[ ]"
	if on {
		box = "[" + st.TextSuccess.Render(g.Checked) + "]"
	}
	p := r.item.Rel
	if r.item.Kind == gitdiff.Renamed && r.item.OldRel != "" {
		p = r.item.OldRel + " -> " + r.item.Rel
	}
	cell := pathCell(th, p, pathW, i == m.cursor)
	size := st.FileSize.Render(format.Size(r.item.Size))
	if isDel {
		size = st.FileSize.Render("delete")
	}
	line := "  " + gutter + box + "  " + kindBadge(th, r.item.Kind) + "  " + cell + "  " + size
	if !on {
		line = "  " + gutter + box + "  " + st.RowDisabled.Render(string(r.item.Kind)+"  "+stripPad(p, pathW)) + "  " + size
	}
	return line
}

func stripPad(p string, w int) string {
	p = format.LeftTruncate(p, w, "…")
	return p + strings.Repeat(" ", max(0, w-lipgloss.Width(p)))
}

func kindBadge(th theme.Theme, k gitdiff.Kind) string {
	st := th.Styles
	switch k {
	case gitdiff.Added:
		return st.DiffAdd.Render("A")
	case gitdiff.Deleted:
		return st.DiffDelete.Render("D")
	case gitdiff.Renamed:
		return st.DiffRename.Render("R")
	}
	return st.DiffModify.Render("M")
}

func (m *pushModel) dockView() string {
	th := m.in.Theme
	st := th.Styles
	ups, dels := m.selection()
	var bytes int64
	for _, it := range ups {
		bytes += it.Size
	}
	env := strings.ToUpper(m.in.Target.EnvLabel)
	style := st.TargetBannerStaging
	if m.in.Target.Live {
		style = st.TargetBannerLive
	}
	text := fmt.Sprintf("%d %s (%s) %s %d deletes %s %s (%s)", len(ups), pl(len(ups), "upload"), format.Size(bytes), th.Glyphs.Sep, len(dels), "→", m.in.Target.Host, env)
	var right string
	if m.phase == phaseGate {
		cancel, upload := st.ButtonPrimary.Render("Cancel"), st.ButtonNeutral.Render(th.Glyphs.Up+" Upload")
		if m.dockOK {
			cancel, upload = st.ButtonNeutral.Render("Cancel"), st.ButtonPrimary.Render(th.Glyphs.Up+" Upload")
		}
		right = cancel + "  " + upload
	} else {
		right = st.ButtonNeutral.Render("enter Confirm")
	}
	left := lipgloss.NewStyle().Bold(true).Render("READY") + "  " + text
	gap := m.ch.width - 4 - lipgloss.Width(left) - lipgloss.Width(right)
	if gap < 1 {
		left = truncate(left, m.ch.width-6-lipgloss.Width(right))
		gap = 1
	}
	return style.Width(m.ch.width).Render(left + strings.Repeat(" ", gap) + right)
}

func pl(n int, s string) string {
	if n == 1 {
		return s
	}
	return s + "s"
}

func (m *pushModel) liveModal() string {
	th := m.in.Theme
	st := th.Styles
	ups, dels := m.selection()
	var bytes int64
	for _, it := range ups {
		bytes += it.Size
	}
	changes := fmt.Sprintf("%d uploads (%s)", len(ups), format.Size(bytes))
	if len(dels) > 0 {
		changes += fmt.Sprintf(" %s %s", th.Glyphs.Sep, st.DiffDelete.Render(fmt.Sprintf("%d remote deletes ARMED", len(dels))))
	}
	matched := hostOK(m.hostInput.Value(), m.in.Target.Host)
	var b strings.Builder
	b.WriteString(st.BadgeLive.Render("LIVE") + "  " + lipgloss.NewStyle().Bold(true).Render("Confirm production upload") + "\n\n")
	fmt.Fprintf(&b, "%s  %s\n", st.TextMuted.Render("Target "), m.in.Target.URL)
	fmt.Fprintf(&b, "%s  %s\n", st.TextMuted.Render("Changes"), changes)
	fmt.Fprintf(&b, "%s  %s\n\n", st.TextMuted.Render("Auth   "), m.in.Target.Auth)
	if strings.HasPrefix(m.in.Target.URL, "ftp://") {
		b.WriteString(st.TextWarning.Render(th.Glyphs.Warn+" Plain FTP target: TLS is attempted first, plaintext only as a fallback") + "\n\n")
	}
	b.WriteString("Uploads overwrite live files immediately (no shell rollback).\nType the host name to unlock the upload:\n\n")
	fmt.Fprintf(&b, "Host name: %s\n", lipgloss.NewStyle().Bold(true).Render(m.in.Target.Host))
	in := m.hostInput.View()
	if matched {
		in += "  " + st.TextSuccess.Render(th.Glyphs.OK+" host matches")
	}
	b.WriteString(in + "\n\n")
	label := fmt.Sprintf("%s Upload %d %s", th.Glyphs.Up, len(ups), pl(len(ups), "file"))
	if len(dels) > 0 {
		label = fmt.Sprintf("%s Upload & Delete (%d)", th.Glyphs.Up, len(ups)+len(dels))
	}
	btn := st.ButtonDisabled.Render(label)
	if matched {
		btn = st.ButtonPrimary.Render(label)
	}
	b.WriteString(st.ButtonNeutral.Render("esc Cancel") + "   " + btn)
	style := st.ModalDanger
	if matched {
		style = st.Modal
	}
	return style.Width(min(64, m.ch.width-4)).Render(b.String())
}

func (m *pushModel) progressView(h int) string {
	th := m.in.Theme
	st, g := th.Styles, th.Glyphs
	w := m.ch.width
	var total, sent int64
	done := 0
	for i, it := range m.items {
		if it.Op == deploy.Upload {
			total += it.Size
			sent += m.sent[i]
		}
		if m.status[i] == deploy.Done || m.status[i] == deploy.Failed {
			done++
		}
	}
	pct := 1.0
	if total > 0 {
		pct = float64(sent) / float64(total)
	}
	elapsed := time.Since(m.start)
	speed := float64(sent) / max(elapsed.Seconds(), 0.001)
	eta := "--:--"
	if speed > 0 && total > sent {
		eta = format.Clock(time.Duration(float64(total-sent)/speed) * time.Second)
	}
	head := "  Uploading to " + lipgloss.NewStyle().Bold(true).Render(m.in.Target.Host)
	count := fmt.Sprintf("%d / %d files  ", done, len(m.items))
	lines := []string{
		"",
		head + strings.Repeat(" ", max(1, w-lipgloss.Width(head)-len(count))) + count,
		"  " + m.bar.ViewAs(pct) + fmt.Sprintf("  %3.0f%%   %s / %s", pct*100, format.Size(sent), format.Size(total)),
		"  " + st.TextMuted.Render(fmt.Sprintf("Speed: %s/s %s Elapsed: %s %s ETA: %s", format.Size(int64(speed)), g.Sep, format.Clock(elapsed), g.Sep, eta)),
		"",
		"  " + st.SectionHeader.Render("TRANSFER LOG"),
		"  " + st.Divider.Render(strings.Repeat(g.Rule, max(0, w-4))),
	}
	pathW := max(10, w-2-3-3-2-22-2)
	current := 0
	var log []string
	for i, it := range m.items {
		if m.status[i] == deploy.Running {
			current = len(log)
		}
		log = append(log, m.logRow(i, it, pathW))
	}
	return strings.Join(lines, "\n") + "\n" + window(log, current, h-len(lines))
}

func (m *pushModel) logRow(i int, it deploy.Item, pathW int) string {
	th := m.in.Theme
	st, g := th.Styles, th.Glyphs
	icon, state := st.RowDisabled.Render(g.Queued), st.TextMuted.Render("queued")
	switch m.status[i] {
	case deploy.Running:
		icon = m.conn.spin.View()
		state = ""
		if it.Op == deploy.Upload && it.Size > 0 {
			state = fmt.Sprintf("%s / %s", format.Size(m.sent[i]), format.Size(it.Size))
		}
	case deploy.Done:
		icon, state = st.TextSuccess.Render(g.OK), st.TextMuted.Render(format.Duration(m.took[i]))
	case deploy.Failed:
		icon, state = st.TextDanger.Render(g.Fail), st.TextDanger.Render("failed")
	case deploy.Skipped:
		icon, state = st.TextWarning.Render(g.Warn), st.TextWarning.Render("not attempted")
	}
	op := st.TextWarning.Render(g.Up)
	size := format.Size(it.Size)
	if it.Op == deploy.Delete {
		op, size = st.DiffDelete.Render(g.Delete), "remote"
	}
	return fmt.Sprintf("  %s  %s  %s  %9s  %-14s", icon, op, pathCell(th, it.Rel, pathW, false), size, state)
}

func (m *pushModel) summaryView(h int) string {
	th := m.in.Theme
	st, g := th.Styles, th.Glyphs
	w := m.ch.width
	s := deploy.Summarize(m.results)
	took := format.Duration(time.Since(m.start))
	var card string
	switch {
	case s.OK():
		card = st.CardSuccess.Width(w).Render(
			lipgloss.NewStyle().Bold(true).Render(st.TextSuccess.Render(g.OK)+"  HOIST COMPLETE") + "\n" +
				fmt.Sprintf("   Uploaded %d %s (%s) %s Deleted %d remote %s %s 0 errors %s %s", s.Uploaded, pl(s.Uploaded, "file"), format.Size(s.Bytes), g.Sep, s.Deleted, pl(s.Deleted, "file"), g.Sep, g.Sep, took) + "\n" +
				"   Target: " + m.in.Target.URL)
	default:
		title := fmt.Sprintf("PARTIAL FAILURE — %d OF %d OPERATIONS FAILED", s.Failed, len(m.results))
		if m.aborted {
			title = fmt.Sprintf("ABORTED — %d OF %d NOT ATTEMPTED", s.Skipped, len(m.results))
		}
		card = st.CardError.Width(w).Render(
			lipgloss.NewStyle().Bold(true).Render(g.Fail+"  "+title) + "\n" +
				fmt.Sprintf("   Uploaded %d %s Deleted %d %s Failed %d %s Not attempted %d %s %s", s.Uploaded, g.Sep, s.Deleted, g.Sep, s.Failed, g.Sep, s.Skipped, g.Sep, took) + "\n" +
				fmt.Sprintf("   The server is in a partial state. Press r to retry the %d remaining items.", s.Failed+s.Skipped))
	}
	lines := []string{"", card, ""}
	pathW := max(10, w-24)
	var failed, ok []string
	for _, r := range m.results {
		op := st.TextWarning.Render(g.Up)
		if r.Item.Op == deploy.Delete {
			op = st.DiffDelete.Render(g.Delete)
		}
		switch r.Status {
		case deploy.Failed, deploy.Skipped:
			icon := st.TextDanger.Render(g.Fail)
			reason := "not attempted"
			if r.Err != nil {
				reason = r.Err.Error()
			}
			failed = append(failed,
				fmt.Sprintf("  %s  %s  %s", icon, op, pathCell(th, r.Item.Rel, pathW, true)),
				"        "+st.TextDanger.Render(truncate(reason, w-10)),
				"        "+st.TextMuted.Render(truncate("remote: "+r.Item.Remote, w-10)))
		default:
			size := format.Size(r.Item.Size)
			if r.Item.Op == deploy.Delete {
				size = "remote"
			}
			ok = append(ok, fmt.Sprintf("  %s  %s  %s  %9s  %s", st.TextSuccess.Render(g.OK), op, pathCell(th, r.Item.Rel, pathW-16, false), size, st.TextMuted.Render(format.Duration(r.Took))))
		}
	}
	if len(failed) > 0 {
		lines = append(lines, "  "+st.SectionHeader.Render(fmt.Sprintf("FAILED ITEMS  (%d)", s.Failed+s.Skipped)), "  "+st.Divider.Render(strings.Repeat(g.Rule, max(0, w-4))))
		lines = append(lines, failed...)
		lines = append(lines, "")
		if !m.showDone {
			lines = append(lines, "  "+st.SectionHeader.Render(fmt.Sprintf("SUCCEEDED  (%d)", len(ok)))+st.TextMuted.Render(" — press l to expand"))
		}
	}
	if len(failed) == 0 || m.showDone {
		lines = append(lines, "  "+st.SectionHeader.Render("COMPLETED OPERATIONS"), "  "+st.Divider.Render(strings.Repeat(g.Rule, max(0, w-4))))
		lines = append(lines, ok...)
	}
	m.sumCursor = min(m.sumCursor, max(0, len(lines)-h))
	return window(lines, m.sumCursor+h-1, h)
}

// window returns the h lines around focus so it stays visible.
func window(lines []string, focus, h int) string {
	if h <= 0 {
		return ""
	}
	if len(lines) <= h {
		return strings.Join(lines, "\n")
	}
	start := 0
	if focus >= h {
		start = focus - h + 1
	}
	if start+h > len(lines) {
		start = len(lines) - h
	}
	return strings.Join(lines[start:start+h], "\n")
}
