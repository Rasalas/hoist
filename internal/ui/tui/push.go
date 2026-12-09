package tui

import (
	"context"
	"fmt"
	"os/exec"
	"strings"
	"time"

	"github.com/charmbracelet/bubbles/help"
	"github.com/charmbracelet/bubbles/key"
	"github.com/charmbracelet/bubbles/progress"
	"github.com/charmbracelet/bubbles/textinput"
	"github.com/charmbracelet/bubbles/viewport"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/rasalas/hoist/internal/deploy"
	"github.com/rasalas/hoist/internal/gitdiff"
	"github.com/rasalas/hoist/internal/remote"
	"github.com/rasalas/hoist/internal/ui/format"
	"github.com/rasalas/hoist/internal/ui/theme"
)

// PushInput is everything the push (and rollback) screens need.
type PushInput struct {
	Theme        theme.Theme
	Target       TargetInfo
	Title        string // "push" or "rollback"
	Verb         string // button text, e.g. "Upload" or "Roll back"
	DeletesArmed bool   // --delete was passed, or rollback (deletes are part of it)
	DeleteTitle  string // heading of the delete section
	Force        bool   // --force: drift does not block
	Temp         bool
	Connect      ConnectFunc
	// Prepare runs once connected: read the marker, plan, check the server.
	Prepare func(ctx context.Context, c remote.Client, progress func(string)) (*Review, error)
	// Execute runs the selection; clean removes leftover temp files first.
	Execute func(ctx context.Context, c remote.Client, ups, dels []deploy.Item, clean bool, on func(deploy.Event)) deploy.Outcome
	// Edit, when set, reopens the editor from the review (key e); Prepare runs again afterwards.
	Edit func() *exec.Cmd
	// Final reports outcomes that close the screen at once; the caller explains them.
	Final func(deploy.Outcome) bool
}

// Review is the prepared plan shown for confirmation.
type Review struct {
	RangeLabel string // app bar, e.g. "a1b2c3d..HEAD (4 commits)"
	Extra      string // second banner line, e.g. "deployed: a1b2c3d (2026-12-01, tbuck)"
	Notices    []string
	Uploads    []deploy.Item
	Deletes    []deploy.Item
	Drift      map[string]Drift // by remote path
	Leftovers  []string
	Empty      string // shown instead of the list when there is nothing to do
	Diff       string // unified diff shown below the list (hoist edit)
}

// Drift explains why a file is blocked and how the server copy differs.
type Drift struct {
	Reason string
	Diff   string
}

// PushOutcome is the result after the TUI exits.
type PushOutcome struct {
	Outcome    *deploy.Outcome // nil when nothing ran
	Aborted    bool            // user quit before or during the transfer
	ConnectErr error
	PrepareErr error
	Client     remote.Client // caller closes it
	Took       time.Duration
}

type phase int

const (
	phaseConnecting phase = iota
	phasePreparing
	phaseReview
	phaseGate
	phaseProgress
	phaseSummary
)

type row struct {
	item     deploy.Item
	selected bool
}

type preparedMsg struct {
	review *Review
	err    error
}
type prepareProgressMsg string
type editedMsg struct{ err error }
type runEventMsg deploy.Event
type runDoneMsg deploy.Outcome

type pushModel struct {
	in    PushInput
	ch    chrome
	help  help.Model
	phase phase
	conn  connector

	review   *Review
	prepNote string
	rows     []row // uploads followed by deletes
	nUploads int
	cursor   int
	armed    bool
	clean    bool // remove leftovers

	diffOpen   bool
	diffView   viewport.Model
	diffTop    int  // first line of Review.Diff shown in the review
	blockModal bool // selected files drifted and --force is off

	hostInput textinput.Model // LIVE gate
	hostErr   string          // why enter did not unlock the gate
	dockOK    bool            // STAGING dock: focus on Upload

	client   remote.Client
	auth     string
	items    []deploy.Item
	status   []deploy.Status
	sent     []int64
	took     []time.Duration
	errs     []error
	stage    deploy.Stage
	start    time.Time
	cancel   context.CancelFunc
	aborting bool
	bar      progress.Model

	outcome    *deploy.Outcome
	showDone   bool
	aborted    bool
	connectErr error
	prepareErr error
	sumCursor  int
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
	out := PushOutcome{Outcome: fm.outcome, Aborted: fm.aborted, ConnectErr: fm.connectErr, PrepareErr: fm.prepareErr, Client: fm.client}
	if !fm.start.IsZero() {
		out.Took = time.Since(fm.start)
	}
	return out, nil
}

func newPushModel(in PushInput, b *Bridge) *pushModel {
	if in.Title == "" {
		in.Title = "push"
	}
	if in.Verb == "" {
		in.Verb = "Upload"
	}
	if in.DeleteTitle == "" {
		in.DeleteTitle = "REMOTE DELETES"
	}
	m := &pushModel{in: in, ch: chrome{th: in.Theme}, help: theme.NewHelp(in.Theme), armed: in.DeletesArmed}
	m.hostInput = textinput.New()
	theme.ApplyTextInput(in.Theme, &m.hostInput)
	// No placeholder: textinput shows only its first character at Width 0, which reads as typed input.
	m.conn = newConnector(in.Theme, b, in.Connect)
	m.bar = theme.NewProgress(in.Theme, 40)
	m.diffView = viewport.New(0, 0)
	return m
}

// setReview fills the rows from a prepared plan.
func (m *pushModel) setReview(r *Review) {
	m.review = r
	m.rows = nil
	for _, it := range r.Uploads {
		m.rows = append(m.rows, row{item: it, selected: true})
	}
	m.nUploads = len(r.Uploads)
	for _, it := range r.Deletes {
		m.rows = append(m.rows, row{item: it, selected: m.in.DeletesArmed})
	}
	m.cursor = 0
	m.phase = phaseReview
}

func (m *pushModel) Init() tea.Cmd { return m.conn.start() }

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

func (m *pushModel) drift(it deploy.Item) (Drift, bool) {
	if m.review == nil {
		return Drift{}, false
	}
	d, ok := m.review.Drift[it.Remote]
	return d, ok
}

// blocked counts selected items that drifted.
func (m *pushModel) blocked() int {
	if m.in.Force {
		return 0
	}
	ups, dels := m.selection()
	n := 0
	for _, it := range append(ups, dels...) {
		if _, ok := m.drift(it); ok {
			n++
		}
	}
	return n
}

func (m *pushModel) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	if ws, ok := msg.(tea.WindowSizeMsg); ok {
		m.ch.width, m.ch.height = ws.Width, ws.Height
		m.bar.Width = max(10, ws.Width-36)
		m.diffView.Width, m.diffView.Height = max(10, ws.Width-4), max(3, ws.Height-12)
		return m, nil
	}
	if cmd, handled := m.conn.update(msg); handled {
		return m, cmd
	}
	switch msg := msg.(type) {
	case connectedMsg:
		if msg.err != nil {
			m.conn.busy = false
			m.connectErr = msg.err
			m.aborted = isCancel(msg.err)
			return m, tea.Quit
		}
		m.client, m.auth = msg.client, msg.auth
		m.in.Target.Auth = msg.auth
		m.in.Target.Security = msg.client.Security()
		m.in.Target.Plaintext = msg.client.Plaintext()
		m.prepNote = "Reading the deploy marker " + m.in.Theme.Glyphs.Ellipsis
		return m, m.prepare()
	case editedMsg:
		if msg.err != nil {
			m.prepareErr = fmt.Errorf("editor: %w", msg.err)
			return m, tea.Quit
		}
		m.prepNote = "Comparing your changes " + m.in.Theme.Glyphs.Ellipsis
		return m, m.prepare()
	case prepareProgressMsg:
		m.prepNote = string(msg)
		return m, nil
	case preparedMsg:
		m.conn.busy = false
		if msg.err != nil {
			m.prepareErr = msg.err
			return m, tea.Quit
		}
		if msg.review.Extra != "" {
			m.in.Target.Extra = msg.review.Extra
		}
		m.setReview(msg.review)
		return m, nil
	case runEventMsg:
		m.onEvent(deploy.Event(msg))
		return m, nil
	case runDoneMsg:
		out := deploy.Outcome(msg)
		m.outcome = &out
		if m.in.Final != nil && m.in.Final(out) {
			return m, tea.Quit
		}
		m.phase = phaseSummary
		m.cancel = nil
		m.conn.busy = false
		if m.aborting && out.State == deploy.Unchanged {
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

// prepare runs Prepare in the background.
func (m *pushModel) prepare() tea.Cmd {
	m.phase = phasePreparing
	m.conn.busy = true
	client, prep, p := m.client, m.in.Prepare, m.conn.bridge.p
	return tea.Batch(m.conn.spin.Tick, func() tea.Msg {
		r, err := prep(context.Background(), client, func(s string) { p.Send(prepareProgressMsg(s)) })
		return preparedMsg{review: r, err: err}
	})
}

func isCancel(err error) bool {
	return err != nil && strings.Contains(err.Error(), ErrCancelled.Error())
}

func (m *pushModel) key(k tea.KeyMsg) (tea.Model, tea.Cmd) {
	s := k.String()
	if m.diffOpen {
		switch s {
		case "esc", "q", "v", "enter":
			m.diffOpen = false
			return m, nil
		case "ctrl+c":
			m.aborted = true
			return m, tea.Quit
		}
		var cmd tea.Cmd
		m.diffView, cmd = m.diffView.Update(k)
		return m, cmd
	}
	if m.blockModal {
		if s == "ctrl+c" {
			m.aborted = true
			return m, tea.Quit
		}
		m.blockModal = false
		return m, nil
	}
	switch m.phase {
	case phaseConnecting, phasePreparing:
		if s == "ctrl+c" || s == "q" {
			m.aborted = true
			return m, tea.Quit
		}
	case phaseReview:
		return m.reviewKey(s)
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
					return m, m.startRun()
				}
				m.hostErr = "Host name does not match"
				if strings.TrimSpace(m.hostInput.Value()) == "" {
					m.hostErr = "Type the host name first"
				}
				return m, nil
			}
			var cmd tea.Cmd
			m.hostInput, cmd = m.hostInput.Update(k)
			m.hostErr = ""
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
			return m, m.startRun()
		}
		return m, nil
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
			if m.canRetry() {
				m.aborting = false
				return m, m.startRun()
			}
		}
	}
	return m, nil
}

// canRetry is true when the last run left the server as it was.
func (m *pushModel) canRetry() bool {
	return m.outcome != nil && m.client != nil && (m.outcome.State == deploy.Unchanged || m.outcome.State == deploy.Restored)
}

func (m *pushModel) reviewKey(s string) (tea.Model, tea.Cmd) {
	if m.review != nil && m.review.Diff != "" {
		lines := strings.Count(m.review.Diff, "\n") + 1
		switch s {
		case "j", "down":
			m.diffTop = min(m.diffTop+1, max(0, lines-1))
			return m, nil
		case "k", "up":
			m.diffTop = max(0, m.diffTop-1)
			return m, nil
		case "pgdown", " ":
			m.diffTop = min(m.diffTop+10, max(0, lines-1))
			return m, nil
		case "pgup":
			m.diffTop = max(0, m.diffTop-10)
			return m, nil
		}
	}
	switch s {
	case "q", "esc", "ctrl+c":
		m.aborted = true
		return m, tea.Quit
	case "e":
		if m.in.Edit != nil {
			if cmd := m.in.Edit(); cmd != nil {
				m.diffTop = 0
				return m, tea.ExecProcess(cmd, func(err error) tea.Msg { return editedMsg{err} })
			}
		}
	case "j", "down":
		m.cursor = max(0, min(len(m.rows)-1, m.cursor+1))
	case "k", "up":
		m.cursor = max(0, m.cursor-1)
	case "g", "home":
		m.cursor = 0
	case "G", "end":
		m.cursor = max(0, len(m.rows)-1)
	case "pgdown":
		m.cursor = max(0, min(len(m.rows)-1, m.cursor+10))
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
	case "v":
		if len(m.rows) > 0 {
			if d, ok := m.drift(m.rows[m.cursor].item); ok {
				m.diffView.SetContent(m.colorDiff(d.Diff))
				m.diffView.GotoTop()
				m.diffOpen = true
			}
		}
	case "x":
		if m.review != nil && len(m.review.Leftovers) > 0 {
			m.clean = !m.clean
		}
	case "?":
		m.help.ShowAll = !m.help.ShowAll
	case "enter":
		ups, dels := m.selection()
		if len(ups)+len(dels) == 0 {
			break
		}
		if m.blocked() > 0 {
			m.blockModal = true
			break
		}
		m.phase = phaseGate
		m.dockOK = false
		if m.in.Target.Live {
			m.hostInput.SetValue("")
			m.hostErr = ""
			return m, m.hostInput.Focus()
		}
	}
	return m, nil
}

func hostOK(typed, host string) bool {
	return strings.EqualFold(strings.TrimSpace(typed), host)
}

// startRun executes the selection in the background, streaming events.
func (m *pushModel) startRun() tea.Cmd {
	ups, dels := m.selection()
	items := append(append([]deploy.Item{}, ups...), dels...)
	m.phase = phaseProgress
	m.items = items
	m.status = make([]deploy.Status, len(items))
	m.sent = make([]int64, len(items))
	m.took = make([]time.Duration, len(items))
	m.errs = make([]error, len(items))
	m.stage = deploy.StageUpload
	m.outcome = nil
	m.start = time.Now()
	ctx, cancel := context.WithCancel(context.Background())
	m.cancel = cancel
	m.conn.busy = true
	client, exec, p, clean := m.client, m.in.Execute, m.conn.bridge.p, m.clean
	return tea.Batch(m.conn.spin.Tick, func() tea.Msg {
		out := exec(ctx, client, ups, dels, clean, func(e deploy.Event) { p.Send(runEventMsg(e)) })
		cancel()
		return runDoneMsg(out)
	})
}

func (m *pushModel) onEvent(e deploy.Event) {
	if e.Stage != deploy.StageClean {
		m.stage = e.Stage
	}
	if e.Index < 0 || e.Index >= len(m.status) {
		return
	}
	m.status[e.Index] = e.Status
	if e.Item.Op == deploy.Upload && e.Stage == deploy.StageUpload {
		m.sent[e.Index] = e.Bytes
	}
	if e.Status == deploy.Done || e.Status == deploy.Failed || e.Status == deploy.Staged {
		m.took[e.Index] += e.Took
		m.errs[e.Index] = e.Err
	}
}

func (m *pushModel) colorDiff(d string) string {
	st := m.in.Theme.Styles
	lines := strings.Split(d, "\n")
	for i, l := range lines {
		switch {
		case strings.HasPrefix(l, "+++"), strings.HasPrefix(l, "---"):
			lines[i] = st.SectionHeader.Render(l)
		case strings.HasPrefix(l, "+"):
			lines[i] = st.DiffAdd.UnsetBold().Render(l)
		case strings.HasPrefix(l, "-"):
			lines[i] = st.DiffDelete.UnsetBold().Render(l)
		case strings.HasPrefix(l, "@@"):
			lines[i] = st.TextMuted.Render(l)
		}
	}
	return strings.Join(lines, "\n")
}

// ---- view ----

func (m *pushModel) View() string {
	if m.ch.width == 0 {
		return ""
	}
	if m.ch.tooSmall() {
		return m.ch.tooSmallView()
	}
	th := m.in.Theme
	g := th.Glyphs
	wide := m.ch.width >= wideWidth
	title := m.in.Title
	screen := map[phase]string{phaseConnecting: title + " " + g.Sep + " connecting", phasePreparing: title + " " + g.Sep + " checking server",
		phaseReview: title, phaseGate: title, phaseProgress: title + " " + g.Sep + " " + m.stageWord(), phaseSummary: title + " " + g.Sep + " " + m.summaryWord()}[m.phase]
	rangeLabel := ""
	if m.review != nil {
		rangeLabel = m.review.RangeLabel
	}
	top := []string{
		m.ch.appBar(screen, rangeLabel),
		m.ch.rule(),
		m.ch.banner(m.in.Target, bannerMeta(m.in.Target, wide)),
		m.ch.rule(),
	}
	st := th.Styles
	if m.review != nil && m.phase <= phaseGate {
		for _, n := range m.review.Notices {
			top = append(top, m.ch.notice(st.NoticeWarning, g.Warn+" "+n))
		}
		if n := len(m.review.Leftovers); n > 0 {
			state := "kept (press x to remove them first)"
			if m.clean {
				state = "will be removed first (x to keep)"
			}
			top = append(top, m.ch.notice(st.NoticeWarning, fmt.Sprintf("%s %d temp %s from an interrupted run: %s", g.Warn, n, pl(n, "file"), state)))
		}
		if n := len(m.review.Drift); n > 0 && !m.in.Force {
			top = append(top, m.ch.notice(st.NoticeDanger, fmt.Sprintf("%s %d %s changed on the server since the base %s v shows the diff, space deselects", g.Fail, n, pl(n, "file"), g.Sep)))
		}
	}
	for _, n := range m.conn.notices {
		top = append(top, m.ch.notice(st.NoticeWarning, g.Warn+" "+n))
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
	case m.diffOpen:
		m.diffView.Height = max(3, bodyH-2)
		m.diffView.Width = max(10, m.ch.width-4)
		head := "  " + st.SectionHeader.Render("SERVER CHANGES") + "  " + st.TextMuted.Render(m.rows[m.cursor].item.Rel)
		body = head + "\n\n" + indent(m.diffView.View(), "  ")
	case m.blockModal:
		body = m.ch.overlay(m.blockView(), bodyH)
	case m.phase == phaseGate && m.in.Target.Live:
		body = m.ch.overlay(m.liveModal(), bodyH)
	case m.phase == phaseConnecting:
		body = fit("\n  "+m.conn.spin.View()+" Connecting to "+m.in.Target.Host+" "+g.Ellipsis, bodyH)
	case m.phase == phasePreparing:
		body = fit("\n  "+m.conn.spin.View()+" "+m.prepNote, bodyH)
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

func indent(s, pre string) string {
	lines := strings.Split(s, "\n")
	for i := range lines {
		lines[i] = pre + lines[i]
	}
	return strings.Join(lines, "\n")
}

func (m *pushModel) stageWord() string {
	switch m.stage {
	case deploy.StageUpload:
		if m.in.Temp {
			return "uploading (phase 1/2)"
		}
		return "uploading"
	case deploy.StageSwap:
		return "swapping (phase 2/2)"
	case deploy.StageDelete:
		return "deleting"
	case deploy.StageMarker:
		return "writing marker"
	case deploy.StageRestore:
		return "restoring"
	}
	return "cleaning"
}

func (m *pushModel) summaryWord() string {
	if m.outcome == nil {
		return "aborted"
	}
	switch m.outcome.State {
	case deploy.Complete:
		return "complete"
	case deploy.Unchanged:
		if m.aborted {
			return "aborted"
		}
		return "failed, nothing changed"
	case deploy.Restored:
		return "failed, restored"
	case deploy.MarkerFailed:
		return "marker not written"
	}
	return "server in a mixed state"
}

func (m *pushModel) exitCode() int {
	if m.outcome == nil {
		return 130
	}
	switch m.outcome.State {
	case deploy.Complete:
		return 0
	case deploy.Inconsistent:
		return 4
	case deploy.Unchanged:
		if m.aborted {
			return 130
		}
	}
	return 1
}

func (m *pushModel) footerKeys() ([]key.Binding, string) {
	b := func(k, d string) key.Binding { return key.NewBinding(key.WithKeys(k), key.WithHelp(k, d)) }
	switch {
	case m.conn.modalOpen():
		return []key.Binding{b("enter", "confirm"), b("tab", "toggle"), b("esc", "cancel")}, ""
	case m.diffOpen:
		return []key.Binding{b("j/k", "scroll"), b("esc", "back")}, ""
	case m.blockModal:
		return []key.Binding{b("any key", "back to the list")}, ""
	case m.phase == phaseGate && m.in.Target.Live:
		return []key.Binding{b("type", "exact hostname to unlock"), b("enter", "submit"), b("esc", "cancel")}, ""
	case m.phase == phaseGate:
		return []key.Binding{b("tab", "switch"), b("enter", "choose"), b("esc", "back")}, ""
	case m.phase == phaseConnecting:
		return []key.Binding{b("ctrl+c", "quit")}, "connecting"
	case m.phase == phasePreparing:
		return []key.Binding{b("ctrl+c", "quit")}, "checking server"
	case m.phase == phaseProgress:
		done := 0
		for _, s := range m.status {
			if s == deploy.Done || s == deploy.Failed || (s == deploy.Staged && m.stage == deploy.StageUpload) {
				done++
			}
		}
		st := fmt.Sprintf("%s %d/%d", m.stageWord(), done, len(m.items))
		if m.stage != deploy.StageUpload {
			return []key.Binding{b("ctrl+c", "ignored while swapping")}, st
		}
		if m.aborting {
			return []key.Binding{b("ctrl+c", "kill immediately")}, "aborting, removing temp files " + m.in.Theme.Glyphs.Ellipsis
		}
		return []key.Binding{b("ctrl+c", "abort (nothing goes live)")}, st
	case m.phase == phaseSummary:
		ks := []key.Binding{b("enter", "exit"), b("l", "toggle succeeded")}
		if m.canRetry() {
			ks = append([]key.Binding{b("r", "retry")}, ks...)
		}
		return ks, fmt.Sprintf("exit: %d", m.exitCode())
	}
	if m.review != nil && m.in.Edit != nil {
		ks := []key.Binding{b("e", "edit again"), b("q", "quit")}
		if len(m.rows) > 0 {
			ks = append([]key.Binding{b("enter", "confirm"), b("j/k", "scroll diff")}, ks...)
		}
		return ks, ""
	}
	ks := []key.Binding{b("enter", "confirm"), b("space", "toggle"), b("a", "all/none")}
	if len(m.rows) > m.nUploads {
		ks = append(ks, b("d", "deletes "+m.armedWord()))
	}
	if m.review != nil && len(m.review.Drift) > 0 {
		ks = append(ks, b("v", "diff"))
	}
	return append(ks, b("?", "help"), b("q", "quit")), ""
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
		st.SectionHeader.Render(" Server    ") + "  " + st.FooterKey.Render("v") + " diff of a file changed on the server  " + st.FooterKey.Render("x") + " remove leftover temp files",
		st.SectionHeader.Render(" Actions   ") + "  " + st.FooterKey.Render("enter") + " confirm gate  " + st.FooterKey.Render("q") + " quit without changing anything",
	}
	return strings.Join(lines, "\n")
}

func (m *pushModel) reviewView(h int) string {
	th := m.in.Theme
	st, g := th.Styles, th.Glyphs
	w := m.ch.width
	if len(m.rows) == 0 {
		msg := "Nothing to " + strings.ToLower(m.in.Verb) + "."
		if m.review != nil && m.review.Empty != "" {
			msg = m.review.Empty
		}
		hint := "Press q to quit."
		if m.in.Edit != nil {
			hint = "Press e to edit again or q to quit."
		}
		return "\n  " + msg + "\n\n  " + st.TextMuted.Render(hint)
	}
	ups, dels := m.selection()
	var bytes int64
	for _, it := range ups {
		bytes += it.Size
	}
	delBox := "[ ] " + titleCase(m.in.DeleteTitle)
	if m.armed {
		delBox = st.DiffDelete.Render("[" + g.Checked + "] " + titleCase(m.in.DeleteTitle) + " ARMED")
	}
	var lines []string
	cursorLine := 0
	head := fmt.Sprintf("  %s   %d of %d selected %s %s", st.SectionHeader.Render("FILES TO UPLOAD"), len(ups), m.nUploads, g.Sep, format.Size(bytes))
	if n := len(m.rows) - m.nUploads; n > 0 {
		right := fmt.Sprintf("%s (%d)  ", delBox, n)
		head += strings.Repeat(" ", max(2, w-lipgloss.Width(head)-lipgloss.Width(right))) + right
	}
	lines = append(lines, head, "  "+st.Divider.Render(strings.Repeat(g.Rule, max(0, w-4))))
	pathW := max(10, w-2-2-3-2-1-2-9-4-3)
	for i, r := range m.rows {
		if i < m.nUploads && r.item.Include && (i == 0 || !m.rows[i-1].item.Include) {
			if i > 0 {
				lines = append(lines, "")
			}
			lines = append(lines, "  "+st.SectionHeader.Render("INCLUDE FILES")+st.TextMuted.Render("   (not in git — backed up, never drift-checked)"))
		}
		if i == m.nUploads {
			lines = append(lines, "")
			if m.armed {
				lines = append(lines, "  "+st.DiffDelete.Render(fmt.Sprintf("%s   ARMED %s %d selected", m.in.DeleteTitle, g.Sep, len(dels))))
			} else {
				lines = append(lines, "  "+st.SectionHeader.Render("EXCLUDED "+m.in.DeleteTitle)+st.TextMuted.Render("   (off by default — press d to opt in)"))
			}
		}
		if i == m.cursor {
			cursorLine = len(lines)
		}
		lines = append(lines, m.reviewRow(i, r, pathW))
		if d, ok := m.drift(r.item); ok && i == m.cursor {
			lines = append(lines, "          "+st.TextDanger.Render(truncate(g.Warn+" "+d.Reason+" — v shows the diff", w-12)))
		}
	}
	if m.review != nil && m.review.Diff != "" {
		lines = append(lines, "", "  "+st.SectionHeader.Render("CHANGES"), "  "+st.Divider.Render(strings.Repeat(g.Rule, max(0, w-4))))
		diff := strings.Split(strings.ReplaceAll(m.review.Diff, "\t", "    "), "\n")
		m.diffTop = min(m.diffTop, max(0, len(diff)-1))
		room := max(1, h-len(lines))
		for _, l := range diff[m.diffTop:min(len(diff), m.diffTop+room)] {
			lines = append(lines, "  "+m.colorDiff(truncate(l, w-4)))
		}
		return strings.Join(lines, "\n")
	}
	return window(lines, cursorLine, h)
}

func titleCase(s string) string {
	words := strings.Fields(strings.ToLower(s))
	if len(words) > 0 {
		words[0] = strings.ToUpper(words[0][:1]) + words[0][1:]
	}
	return strings.Join(words, " ")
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
	flag := "  "
	if _, ok := m.drift(r.item); ok {
		flag = st.TextDanger.Render(g.Warn) + " "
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
	line := "  " + gutter + box + " " + flag + kindBadge(th, r.item.Kind) + "  " + cell + "  " + size
	if !on {
		line = "  " + gutter + box + " " + flag + st.RowDisabled.Render(string(r.item.Kind)+"  "+stripPad(p, pathW)) + "  " + size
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
	text := fmt.Sprintf("%d %s (%s) %s %d %s %s %s (%s)", len(ups), pl(len(ups), "upload"), format.Size(bytes), th.Glyphs.Sep, len(dels), pl(len(dels), "delete"), "→", m.in.Target.Host, env)
	var right string
	if m.phase == phaseGate {
		cancel, upload := st.ButtonPrimary.Render("Cancel"), st.ButtonNeutral.Render(th.Glyphs.Up+" "+m.in.Verb)
		if m.dockOK {
			cancel, upload = st.ButtonNeutral.Render("Cancel"), st.ButtonPrimary.Render(th.Glyphs.Up+" "+m.in.Verb)
		}
		right = cancel + "  " + upload
	} else {
		right = st.ButtonNeutral.Render("enter Confirm")
	}
	left := lipgloss.NewStyle().Bold(true).Render("READY") + "  " + text
	if n := m.blocked(); n > 0 {
		left = lipgloss.NewStyle().Bold(true).Render("BLOCKED") + "  " + fmt.Sprintf("%d selected %s changed on the server", n, pl(n, "file"))
	}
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

func (m *pushModel) blockView() string {
	th := m.in.Theme
	st := th.Styles
	n := m.blocked()
	var b strings.Builder
	b.WriteString(st.TextDanger.Bold(true).Render(th.Glyphs.Fail+" Changed on the server") + "\n\n")
	if n == 1 {
		b.WriteString("1 selected file is not what hoist expected on the server:\nsomeone edited it there, or it already existed.\n\n")
	} else {
		fmt.Fprintf(&b, "%d selected files are not what hoist expected on the server:\nsomeone edited them there, or they already existed.\n\n", n)
	}
	b.WriteString("Deselect them with space, look at the changes with v,\nor quit and re-run with --force to overwrite them.\n\n")
	b.WriteString(st.ButtonPrimary.Render("Back to the list"))
	return st.ModalDanger.Width(min(64, m.ch.width-4)).Render(b.String())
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
		changes += fmt.Sprintf(" %s %s", th.Glyphs.Sep, st.DiffDelete.Render(fmt.Sprintf("%d remote %s ARMED", len(dels), pl(len(dels), "delete"))))
	}
	matched := hostOK(m.hostInput.Value(), m.in.Target.Host)
	var b strings.Builder
	b.WriteString(st.BadgeLive.Render("LIVE") + "  " + lipgloss.NewStyle().Bold(true).Render("Confirm production "+m.in.Title) + "\n\n")
	fmt.Fprintf(&b, "%s  %s\n", st.TextMuted.Render("Target "), m.in.Target.URL)
	fmt.Fprintf(&b, "%s  %s\n", st.TextMuted.Render("Changes"), changes)
	fmt.Fprintf(&b, "%s  %s\n\n", st.TextMuted.Render("Auth   "), m.in.Target.Auth)
	if strings.HasPrefix(m.in.Target.URL, "ftp://") {
		b.WriteString(st.TextWarning.Render(th.Glyphs.Warn+" Plain FTP target: TLS is attempted first, plaintext only as a fallback") + "\n\n")
	}
	b.WriteString("Live files are replaced once every upload has arrived;\nthe originals are kept in .hoist/backups for hoist rollback.\nType the host name to unlock:\n\n")
	fmt.Fprintf(&b, "Host name: %s\n", lipgloss.NewStyle().Bold(true).Render(m.in.Target.Host))
	hi := m.hostInput
	if m.hostErr != "" {
		hi.PromptStyle, hi.TextStyle = st.TextDanger, st.TextDanger
	}
	in := hi.View()
	switch {
	case matched:
		in += "  " + st.TextSuccess.Render(th.Glyphs.OK+" host matches")
	case m.hostErr != "":
		in += "  " + st.TextDanger.Render(th.Glyphs.Fail+" "+m.hostErr)
	}
	b.WriteString(in + "\n\n")
	label := fmt.Sprintf("%s %s %d %s", th.Glyphs.Up, m.in.Verb, len(ups), pl(len(ups), "file"))
	if len(dels) > 0 {
		label = fmt.Sprintf("%s %s & Delete (%d)", th.Glyphs.Up, m.in.Verb, len(ups)+len(dels))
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
		if m.status[i] != deploy.Queued && m.status[i] != deploy.Running {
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
	head := "  " + titleCase(m.stageWord()) + " " + g.Sep + " " + lipgloss.NewStyle().Bold(true).Render(m.in.Target.Host)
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
		if it.Op == deploy.Upload && it.Size > 0 && m.stage == deploy.StageUpload {
			state = fmt.Sprintf("%s / %s", format.Size(m.sent[i]), format.Size(it.Size))
		}
	case deploy.Staged:
		icon, state = st.TextMuted.Render(g.Queued), st.TextMuted.Render("uploaded, waiting")
	case deploy.Done:
		icon, state = st.TextSuccess.Render(g.OK), st.TextMuted.Render(format.Duration(m.took[i]))
	case deploy.Failed:
		icon, state = st.TextDanger.Render(g.Fail), st.TextDanger.Render("failed")
	case deploy.Skipped:
		icon, state = st.TextWarning.Render(g.Warn), st.TextWarning.Render("not applied")
	case deploy.RolledBack:
		icon, state = st.TextWarning.Render(g.Down), st.TextWarning.Render("restored")
	}
	op := st.TextWarning.Render(g.Up)
	size := format.Size(it.Size)
	if it.Op == deploy.Delete {
		op, size = st.DiffDelete.Render(g.Delete), "remote"
	}
	return fmt.Sprintf("  %s  %s  %s  %9s  %-17s", icon, op, pathCell(th, it.Rel, pathW, false), size, state)
}

func (m *pushModel) summaryView(h int) string {
	th := m.in.Theme
	st, g := th.Styles, th.Glyphs
	w := m.ch.width
	out := m.outcome
	if out == nil {
		return ""
	}
	s := deploy.Summarize(out.Results)
	took := format.Duration(out.Took)
	bold := lipgloss.NewStyle().Bold(true)
	var card string
	switch out.State {
	case deploy.Complete:
		card = st.CardSuccess.Width(w).Render(
			bold.Render(st.TextSuccess.Render(g.OK)+"  "+strings.ToUpper(m.in.Title)+" COMPLETE") + "\n" +
				fmt.Sprintf("   Uploaded %d %s (%s) %s Deleted %d remote %s %s %s", s.Uploaded, pl(s.Uploaded, "file"), format.Size(s.Bytes), g.Sep, s.Deleted, pl(s.Deleted, "file"), g.Sep, took) + "\n" +
				"   Target: " + m.in.Target.URL)
	case deploy.MarkerFailed:
		card = st.CardError.Width(w).Render(
			bold.Render(g.Warn+"  FILES LIVE, DEPLOY MARKER NOT WRITTEN") + "\n" +
				"   " + truncate(out.Err.Error(), w-6) + "\n" +
				"   The next --since remote uses the previous marker.")
	default:
		title, detail := "", ""
		switch out.State {
		case deploy.Unchanged:
			title = "FAILED BEFORE THE SWAP — NOTHING CHANGED"
			if m.aborted {
				title = "ABORTED — NOTHING CHANGED"
			}
			detail = "Temp files were removed; live files are untouched."
		case deploy.Restored:
			title = "FAILED DURING THE SWAP — ORIGINALS RESTORED"
			detail = fmt.Sprintf("%d swapped %s put back from the backup.", s.RolledBack, map[bool]string{true: "file was", false: "files were"}[s.RolledBack == 1])
		case deploy.Inconsistent:
			title = "SERVER IN A MIXED STATE"
			detail = fmt.Sprintf("Restoring failed for %d %s; see below. Fix the cause, then hoist rollback.", len(out.RestoreErrs), pl(len(out.RestoreErrs), "file"))
		}
		reason := ""
		if out.Err != nil && !m.aborted {
			reason = "\n   " + truncate(out.Err.Error(), w-6)
		}
		hint := ""
		if m.canRetry() {
			hint = " Press r to retry."
		}
		card = st.CardError.Width(w).Render(bold.Render(g.Fail+"  "+title) + reason + "\n   " + detail + hint)
	}
	lines := []string{"", card, ""}
	pathW := max(10, w-24)
	var bad, ok []string
	for _, e := range out.RestoreErrs {
		bad = append(bad, "  "+st.TextDanger.Render(g.Fail)+"  "+st.TextDanger.Render(truncate("restore: "+e.Error(), w-8)))
	}
	for _, r := range out.Results {
		op := st.TextWarning.Render(g.Up)
		if r.Item.Op == deploy.Delete {
			op = st.DiffDelete.Render(g.Delete)
		}
		switch r.Status {
		case deploy.Failed:
			bad = append(bad,
				fmt.Sprintf("  %s  %s  %s", st.TextDanger.Render(g.Fail), op, pathCell(th, r.Item.Rel, pathW, true)),
				"        "+st.TextDanger.Render(truncate(fmt.Sprint(r.Err), w-10)),
				"        "+st.TextMuted.Render(truncate("remote: "+r.Item.Remote, w-10)))
		case deploy.Done:
			size := format.Size(r.Item.Size)
			if r.Item.Op == deploy.Delete {
				size = "remote"
			}
			ok = append(ok, fmt.Sprintf("  %s  %s  %s  %9s  %s", st.TextSuccess.Render(g.OK), op, pathCell(th, r.Item.Rel, pathW-16, false), size, st.TextMuted.Render(format.Duration(r.Took))))
		default:
			word := "not applied"
			if r.Status == deploy.RolledBack {
				word = "restored"
			}
			ok = append(ok, fmt.Sprintf("  %s  %s  %s  %s", st.TextWarning.Render(g.Warn), op, pathCell(th, r.Item.Rel, pathW-16, false), st.TextMuted.Render(word)))
		}
	}
	if len(bad) > 0 {
		lines = append(lines, "  "+st.SectionHeader.Render("FAILED"), "  "+st.Divider.Render(strings.Repeat(g.Rule, max(0, w-4))))
		lines = append(lines, bad...)
		lines = append(lines, "")
		if !m.showDone {
			lines = append(lines, "  "+st.SectionHeader.Render(fmt.Sprintf("OTHER FILES  (%d)", len(ok)))+st.TextMuted.Render(" — press l to expand"))
		}
	}
	if len(bad) == 0 || m.showDone {
		lines = append(lines, "  "+st.SectionHeader.Render("OPERATIONS"), "  "+st.Divider.Render(strings.Repeat(g.Rule, max(0, w-4))))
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
