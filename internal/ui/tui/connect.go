package tui

import (
	"context"
	"errors"
	"fmt"
	"runtime"
	"strings"

	"github.com/charmbracelet/bubbles/spinner"
	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/rasalas/hoist/internal/remote"
	"github.com/rasalas/hoist/internal/secret"
	"github.com/rasalas/hoist/internal/ui/theme"
)

// ErrCancelled is returned to the connect goroutine when the user closes a modal.
var ErrCancelled = errors.New("cancelled by user")

// Bridge lets code running outside the Bubble Tea loop (dialing, secret
// resolution) ask the user through modals and report warnings.
type Bridge struct {
	p *tea.Program
}

// Attach binds the bridge to a running program.
func (b *Bridge) Attach(p *tea.Program) { b.p = p }

type secretReply struct {
	value string
	store bool
	err   error
}

type secretAskMsg struct {
	req      secret.Request
	checked  []secret.Check
	canStore bool
	reply    chan secretReply
}

type hostKeyAskMsg struct {
	q     remote.HostKeyQuestion
	reply chan bool
}

type (
	warnMsg string
	infoMsg string
)

// PromptSecret implements secret.Prompter.
func (b *Bridge) PromptSecret(req secret.Request, checked []secret.Check, canStore bool) (string, bool, error) {
	ch := make(chan secretReply, 1)
	b.p.Send(secretAskMsg{req: req, checked: checked, canStore: canStore, reply: ch})
	r := <-ch
	return r.value, r.store, r.err
}

// ConfirmHostKey asks whether to trust an unknown SFTP host key.
func (b *Bridge) ConfirmHostKey(q remote.HostKeyQuestion) (bool, error) {
	ch := make(chan bool, 1)
	b.p.Send(hostKeyAskMsg{q: q, reply: ch})
	return <-ch, nil
}

// Warn shows a warning strip instead of writing to the terminal.
func (b *Bridge) Warn(s string) { b.p.Send(warnMsg(s)) }

// Info shows an informational line, such as a password saved to the Keychain.
func (b *Bridge) Info(s string) { b.p.Send(infoMsg(s)) }

// ConnectFunc dials the target. It may call back into the Bridge.
type ConnectFunc func(ctx context.Context, b *Bridge) (client remote.Client, authSource string, err error)

type connectedMsg struct {
	client remote.Client
	auth   string
	err    error
}

// connector is the shared connecting state with its modals.
type connector struct {
	th      theme.Theme
	spin    spinner.Model
	bridge  *Bridge
	connect ConnectFunc
	busy    bool
	notices []string
	infos   []string

	secretAsk *secretAskMsg
	pw        textinput.Model
	save      bool

	hostAsk *hostKeyAskMsg
	hkTrust bool // focus on "Trust" button
}

func newConnector(th theme.Theme, b *Bridge, fn ConnectFunc) connector {
	pw := textinput.New()
	theme.ApplyPassword(th, &pw)
	return connector{th: th, spin: theme.NewSpinner(th), bridge: b, connect: fn, pw: pw}
}

func (c *connector) start() tea.Cmd {
	c.busy = true
	fn, b := c.connect, c.bridge
	return tea.Batch(c.spin.Tick, func() tea.Msg {
		client, auth, err := fn(context.Background(), b)
		return connectedMsg{client: client, auth: auth, err: err}
	})
}

// modalOpen reports whether a modal currently owns the keyboard.
func (c *connector) modalOpen() bool { return c.secretAsk != nil || c.hostAsk != nil }

// update handles connector messages. handled=false means the caller should process msg.
func (c *connector) update(msg tea.Msg) (tea.Cmd, bool) {
	switch msg := msg.(type) {
	case spinner.TickMsg:
		if !c.busy {
			return nil, true
		}
		var cmd tea.Cmd
		c.spin, cmd = c.spin.Update(msg)
		return cmd, true
	case warnMsg:
		c.notices = append(c.notices, string(msg))
		return nil, true
	case infoMsg:
		c.infos = append(c.infos, string(msg))
		return nil, true
	case secretAskMsg:
		c.secretAsk = &msg
		c.save = false
		c.pw.SetValue("")
		return c.pw.Focus(), true
	case hostKeyAskMsg:
		c.hostAsk = &msg
		c.hkTrust = false
		return nil, true
	case tea.KeyMsg:
		if c.secretAsk != nil {
			return c.secretKey(msg), true
		}
		if c.hostAsk != nil {
			c.hostKey(msg)
			return nil, true
		}
	}
	return nil, false
}

func (c *connector) secretKey(msg tea.KeyMsg) tea.Cmd {
	switch msg.String() {
	case "esc", "ctrl+c":
		c.secretAsk.reply <- secretReply{err: ErrCancelled}
		c.secretAsk = nil
		c.pw.Blur()
		return nil
	case "tab", "shift+tab":
		if c.secretAsk.canStore {
			c.save = !c.save
		}
		return nil
	case "enter":
		c.secretAsk.reply <- secretReply{value: c.pw.Value(), store: c.save && c.secretAsk.canStore}
		c.secretAsk = nil
		c.pw.SetValue("") // never keep the secret in the model longer than needed
		c.pw.Blur()
		return nil
	}
	var cmd tea.Cmd
	c.pw, cmd = c.pw.Update(msg)
	return cmd
}

func (c *connector) hostKey(msg tea.KeyMsg) {
	switch msg.String() {
	case "tab", "shift+tab", "left", "right", "h", "l":
		c.hkTrust = !c.hkTrust
	case "esc", "ctrl+c", "n":
		c.hostAsk.reply <- false
		c.hostAsk = nil
	case "enter":
		c.hostAsk.reply <- c.hkTrust
		c.hostAsk = nil
	}
}

// modalView renders the open modal, if any.
func (c *connector) modalView(t TargetInfo, width, height int) string {
	st := c.th.Styles
	w := min(64, width-4)
	switch {
	case c.secretAsk != nil:
		a := c.secretAsk
		compact := height < 24
		gap := "\n"
		if compact {
			gap = ""
		}
		var b strings.Builder
		b.WriteString(lipgloss.NewStyle().Bold(true).Render("Password required") + "\n" + gap)
		fmt.Fprintf(&b, "%s  %s\n", st.TextMuted.Render("Server"), t.URL)
		if !compact {
			fmt.Fprintf(&b, "%s  %s (%s)\n", st.TextMuted.Render("Target"), t.Name, t.Source)
		}
		if len(a.checked) > 0 {
			if compact {
				var parts []string
				for _, ch := range a.checked {
					parts = append(parts, ch.Source+": "+shortStatus(ch.Status))
				}
				b.WriteString(st.TextMuted.Render(truncate("Checked: "+strings.Join(parts, " "+c.th.Glyphs.Sep+" "), w-6)) + "\n")
			} else {
				b.WriteString("\n" + st.TextMuted.Render("Checked credential stores:") + "\n")
				for _, ch := range a.checked {
					fmt.Fprintf(&b, "  %s %s: %s\n", c.th.Glyphs.Sep, ch.Source, truncate(ch.Status, w-12-len(ch.Source)))
				}
			}
		}
		b.WriteString("\nPassword:\n" + c.pw.View() + "\n")
		if a.canStore && runtime.GOOS == "darwin" {
			box := "[ ]"
			if c.save {
				box = "[" + c.th.Glyphs.Checked + "]"
			}
			b.WriteString(gap + box + " Save to macOS Keychain after a successful login\n")
			if !compact {
				b.WriteString(st.TextMuted.Render("    (unchecked: kept in memory for this run only)") + "\n")
			}
		}
		b.WriteString("\n" + st.ButtonNeutral.Render("esc Cancel") + "   " + st.ButtonPrimary.Render("enter Connect"))
		modal := st.Modal
		if compact {
			modal = modal.Padding(0, 2)
		}
		return modal.Width(w).Render(b.String())
	case c.hostAsk != nil:
		q := c.hostAsk.q
		var b strings.Builder
		b.WriteString(st.TextWarning.Bold(true).Render(c.th.Glyphs.Warn+" Unknown SFTP host key") + "\n\n")
		fmt.Fprintf(&b, "%s  %s\n", st.TextMuted.Render("Host       "), q.Host)
		fmt.Fprintf(&b, "%s  %s\n", st.TextMuted.Render("Algorithm  "), q.Algorithm)
		fmt.Fprintf(&b, "%s  %s\n\n", st.TextMuted.Render("Fingerprint"), q.Fingerprint)
		b.WriteString("This server has not been seen before (first use).\nCompare the fingerprint with your hosting panel before trusting it.\n\n")
		reject, trust := st.ButtonPrimary.Render("Reject"), st.ButtonNeutral.Render("Trust & save to known_hosts")
		if c.hkTrust {
			reject, trust = st.ButtonNeutral.Render("Reject"), st.ButtonPrimary.Render("Trust & save to known_hosts")
		}
		b.WriteString(reject + "   " + trust)
		return st.ModalDanger.Width(w).Render(b.String())
	}
	return ""
}

// shortStatus keeps the gist of a store's failure for one-line display.
func shortStatus(s string) string {
	if strings.Contains(s, "not found") || strings.Contains(s, "unset") {
		return "not found"
	}
	return truncate(s, 24)
}
