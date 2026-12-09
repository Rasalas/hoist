package tui

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/charmbracelet/bubbles/help"
	"github.com/charmbracelet/bubbles/key"
	"github.com/charmbracelet/bubbles/progress"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/rasalas/hoist/internal/remote"
	"github.com/rasalas/hoist/internal/ui/format"
	"github.com/rasalas/hoist/internal/ui/theme"
)

// BackupInput drives the snapshot progress screen.
type BackupInput struct {
	Theme   theme.Theme
	Target  TargetInfo
	Connect ConnectFunc
	// Run lists and copies the files; report may be called from any goroutine.
	Run func(ctx context.Context, c remote.Client, report func(BackupStatus)) BackupResult
}

// BackupStatus is a progress update.
type BackupStatus struct {
	Listing                   bool
	Files, Done, Linked, Fail int
	Bytes, TotalBytes         int64
	Current                   string
	Err                       error
	Workers                   int
}

// BackupResult is what a finished run reports.
type BackupResult struct {
	ID       string
	Where    string // folder or archive
	Complete bool
	Errors   []string
	Files    int
	Linked   int
	Bytes    int64
	Took     time.Duration
	Err      error // the run could not start or save
}

// BackupOutcome is returned when the screen closes.
type BackupOutcome struct {
	Result     *BackupResult
	Aborted    bool
	ConnectErr error
	Client     remote.Client
}

type backupStatusMsg BackupStatus
type backupDoneMsg BackupResult

type backupModel struct {
	in     BackupInput
	ch     chrome
	help   help.Model
	conn   connector
	bar    progress.Model
	client remote.Client

	status   BackupStatus
	log      []string
	cancel   context.CancelFunc
	stopping bool
	start    time.Time
	result   *BackupResult
	aborted  bool
	connErr  error
}

// RunBackup shows connect, listing and copy progress until the user leaves.
func RunBackup(in BackupInput) (BackupOutcome, error) {
	b := &Bridge{}
	m := &backupModel{in: in, ch: chrome{th: in.Theme}, help: theme.NewHelp(in.Theme), conn: newConnector(in.Theme, b, in.Connect), bar: theme.NewProgress(in.Theme, 40)}
	p := tea.NewProgram(m, tea.WithAltScreen())
	b.Attach(p)
	final, err := p.Run()
	if err != nil {
		return BackupOutcome{}, err
	}
	fm := final.(*backupModel)
	return BackupOutcome{Result: fm.result, Aborted: fm.aborted, ConnectErr: fm.connErr, Client: fm.client}, nil
}

func (m *backupModel) Init() tea.Cmd { return m.conn.start() }

func (m *backupModel) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	if ws, ok := msg.(tea.WindowSizeMsg); ok {
		m.ch.width, m.ch.height = ws.Width, ws.Height
		m.bar.Width = max(10, ws.Width-40)
		return m, nil
	}
	if cmd, handled := m.conn.update(msg); handled {
		return m, cmd
	}
	switch msg := msg.(type) {
	case connectedMsg:
		if msg.err != nil {
			m.conn.busy = false
			m.connErr = msg.err
			m.aborted = isCancel(msg.err)
			return m, tea.Quit
		}
		m.client = msg.client
		m.in.Target.Auth = msg.auth
		m.in.Target.Security = msg.client.Security()
		m.in.Target.Plaintext = msg.client.Plaintext()
		m.status.Listing = true
		m.start = time.Now()
		ctx, cancel := context.WithCancel(context.Background())
		m.cancel = cancel
		run, client, p := m.in.Run, m.client, m.conn.bridge.p
		return m, func() tea.Msg {
			r := run(ctx, client, func(s BackupStatus) { p.Send(backupStatusMsg(s)) })
			cancel()
			return backupDoneMsg(r)
		}
	case backupStatusMsg:
		s := BackupStatus(msg)
		if !s.Listing && s.Current != "" && s.Done != m.status.Done {
			st, g := m.in.Theme.Styles, m.in.Theme.Glyphs
			line := st.TextSuccess.Render(g.OK) + "  " + s.Current
			if s.Err != nil {
				line = st.TextDanger.Render(g.Fail) + "  " + s.Current + "  " + st.TextDanger.Render(s.Err.Error())
			}
			m.log = append(m.log, line)
			if len(m.log) > 500 {
				m.log = m.log[len(m.log)-500:]
			}
		}
		m.status = s
		return m, nil
	case backupDoneMsg:
		r := BackupResult(msg)
		m.result = &r
		m.conn.busy = false
		m.cancel = nil
		return m, nil
	case tea.KeyMsg:
		s := msg.String()
		switch {
		case m.result != nil:
			if s == "q" || s == "enter" || s == "esc" || s == "ctrl+c" {
				return m, tea.Quit
			}
		case m.cancel != nil:
			if s == "ctrl+c" || s == "q" {
				if m.stopping {
					m.aborted = true
					return m, tea.Quit
				}
				m.stopping = true
				m.cancel()
			}
		default:
			if s == "ctrl+c" || s == "q" {
				m.aborted = true
				return m, tea.Quit
			}
		}
	}
	return m, nil
}

func (m *backupModel) View() string {
	if m.ch.width == 0 {
		return ""
	}
	if m.ch.tooSmall() {
		return m.ch.tooSmallView()
	}
	th := m.in.Theme
	st, g := th.Styles, th.Glyphs
	word := "connecting"
	switch {
	case m.result != nil && m.result.Complete:
		word = "complete"
	case m.result != nil:
		word = "incomplete"
	case m.client != nil && m.status.Listing:
		word = "listing"
	case m.client != nil:
		word = "copying"
	}
	top := []string{m.ch.appBar("backup "+g.Sep+" "+word, ""), m.ch.rule(), m.ch.banner(m.in.Target, bannerMeta(m.in.Target, m.ch.width >= wideWidth)), m.ch.rule()}
	for _, n := range m.conn.notices {
		top = append(top, m.ch.notice(st.NoticeWarning, g.Warn+" "+n))
	}
	b := func(k, d string) key.Binding { return key.NewBinding(key.WithKeys(k), key.WithHelp(k, d)) }
	var keys []key.Binding
	status := ""
	switch {
	case m.conn.modalOpen():
		keys = []key.Binding{b("enter", "confirm"), b("tab", "toggle"), b("esc", "cancel")}
	case m.result != nil:
		keys = []key.Binding{b("enter", "exit")}
	case m.stopping:
		keys, status = []key.Binding{b("ctrl+c", "quit immediately")}, "stopping after the current files "+g.Ellipsis
	case m.cancel != nil:
		keys = []key.Binding{b("ctrl+c", "stop (keeps an incomplete snapshot)")}
		status = fmt.Sprintf("%d/%d files", m.status.Done, m.status.Files)
	default:
		keys = []key.Binding{b("ctrl+c", "quit")}
	}
	foot := []string{m.ch.rule(), m.ch.footer(m.help, keys, status)}
	h := m.ch.height - lipgloss.Height(strings.Join(top, "\n")) - lipgloss.Height(strings.Join(foot, "\n"))
	var body string
	switch {
	case m.conn.modalOpen():
		body = m.ch.overlay(m.conn.modalView(m.in.Target, m.ch.width, h), h)
	case m.result != nil:
		body = m.doneView(h)
	case m.client == nil:
		body = "\n  " + m.conn.spin.View() + " Connecting to " + m.in.Target.Host + " " + g.Ellipsis
	case m.status.Listing:
		body = fmt.Sprintf("\n  %s Listing server files: %d found (%s)", m.conn.spin.View(), m.status.Files, format.Size(m.status.TotalBytes))
	default:
		body = m.copyView(h)
	}
	return strings.Join(append(append(top, fit(body, h)), foot...), "\n")
}

func (m *backupModel) copyView(h int) string {
	st := m.in.Theme.Styles
	s := m.status
	pct := 1.0
	if s.TotalBytes > 0 {
		pct = float64(s.Bytes) / float64(s.TotalBytes)
	}
	lines := []string{
		"",
		fmt.Sprintf("  Copying %d of %d files %s %d unchanged, linked %s %d failed %s %d %s",
			s.Done, s.Files, m.in.Theme.Glyphs.Sep, s.Linked, m.in.Theme.Glyphs.Sep, s.Fail, m.in.Theme.Glyphs.Sep, s.Workers, pl(s.Workers, "connection")),
		"  " + m.bar.ViewAs(pct) + fmt.Sprintf("  %3.0f%%   %s / %s", pct*100, format.Size(s.Bytes), format.Size(s.TotalBytes)),
		"  " + st.TextMuted.Render("Elapsed: "+format.Clock(time.Since(m.start))),
		"",
		"  " + st.SectionHeader.Render("FILES"),
		"  " + st.Divider.Render(strings.Repeat(m.in.Theme.Glyphs.Rule, max(0, m.ch.width-4))),
	}
	room := max(0, h-len(lines))
	from := max(0, len(m.log)-room)
	for _, l := range m.log[from:] {
		lines = append(lines, "  "+l)
	}
	return strings.Join(lines, "\n")
}

func (m *backupModel) doneView(h int) string {
	th := m.in.Theme
	st, g := th.Styles, th.Glyphs
	r := m.result
	bold := lipgloss.NewStyle().Bold(true)
	w := m.ch.width
	var card string
	switch {
	case r.Err != nil && r.ID == "":
		card = st.CardError.Width(w).Render(bold.Render(g.Fail+"  BACKUP FAILED") + "\n   " + truncate(r.Err.Error(), w-6))
	case r.Complete:
		card = st.CardSuccess.Width(w).Render(bold.Render(st.TextSuccess.Render(g.OK)+"  SNAPSHOT COMPLETE") + "\n" +
			fmt.Sprintf("   %d %s (%s), %d unchanged and linked %s %s", r.Files, pl(r.Files, "file"), format.Size(r.Bytes), r.Linked, g.Sep, format.Duration(r.Took)) + "\n" +
			"   " + truncate(r.Where, w-6))
	default:
		detail := fmt.Sprintf("%d %s failed; the snapshot is kept but marked incomplete.", len(r.Errors), pl(len(r.Errors), "file"))
		if m.stopping {
			detail = "Stopped; the files copied so far are kept, marked incomplete."
		}
		card = st.CardError.Width(w).Render(bold.Render(g.Fail+"  SNAPSHOT INCOMPLETE") + "\n   " + detail + "\n   " + truncate(r.Where, w-6))
	}
	lines := []string{"", card, ""}
	if len(r.Errors) > 0 {
		lines = append(lines, "  "+st.SectionHeader.Render("ERRORS"), "  "+st.Divider.Render(strings.Repeat(g.Rule, max(0, w-4))))
		for _, e := range r.Errors {
			lines = append(lines, "  "+st.TextDanger.Render(g.Fail)+"  "+truncate(e, w-8))
		}
	}
	return window(lines, 0, h)
}
