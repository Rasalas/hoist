package cmd

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/rasalas/hoist/internal/config"
	"github.com/rasalas/hoist/internal/deploy"
	"github.com/rasalas/hoist/internal/gitdiff"
	"github.com/rasalas/hoist/internal/remote"
	"github.com/rasalas/hoist/internal/secret"
	"github.com/rasalas/hoist/internal/term"
	"github.com/rasalas/hoist/internal/ui/prompt"
	"github.com/rasalas/hoist/internal/ui/tui"
	"github.com/rasalas/hoist/internal/ui/view"
)

// screen is the inline output of one command: the header, cards printed
// into scrollback, and a live spinner line while something runs. With
// --json it prints nothing; without a terminal it prints the cards without
// the spinner.
type screen struct {
	quiet bool
	anim  bool
	live  *tui.Live
	notes []view.Part // warnings while connecting, shown in the target card
}

// newScreen prints the header of command.
func newScreen(command, meta string) *screen {
	s := &screen{quiet: jsonW != nil, anim: ui.interactive}
	if !s.quiet {
		fmt.Fprintln(term.W, view.Header(term.T, command, meta, term.Width))
		fmt.Fprintln(term.W)
	}
	return s
}

// projectMeta is the header context: project folder and target name.
func projectMeta(s *session) string {
	return filepath.Base(s.project.Root) + " " + term.T.Glyphs.Sep + " " + s.target.Name
}

// spin shows a spinner line with text (only on a terminal).
func (s *screen) spin(text string) {
	if !s.anim || s.quiet {
		return
	}
	if s.live == nil {
		s.live = tui.StartLive(term.W, term.T, term.Width)
	}
	s.live.Line(text)
}

// stop removes the spinner line.
func (s *screen) stop() {
	if s.live != nil {
		s.live.Stop()
		s.live = nil
	}
}

// pause hands the terminal to a prompt while the spinner is running.
func (s *screen) pause() func() {
	if s.live == nil {
		return func() {}
	}
	return s.live.Pause()
}

// print writes a block followed by an empty line.
func (s *screen) print(block string) {
	if s.quiet || block == "" {
		return
	}
	s.stop()
	fmt.Fprintln(term.W, block)
	fmt.Fprintln(term.W)
}

// warn notes a warning for the target card (stderr in --json mode).
func (s *screen) warn(msg string) {
	if s.quiet {
		term.Warn(msg)
		return
	}
	s.notes = append(s.notes, view.Warn(term.T, msg))
}

// warnNow prints a warning right away, above the spinner.
func (s *screen) warnNow(msg string) {
	defer s.pause()()
	term.Warn(msg)
}

func (s *screen) info(msg string) {
	if s.quiet {
		return
	}
	s.notes = append(s.notes, view.Note(term.T, msg))
}

// pausingPrompter stops the spinner while a password or host key is asked.
type pausingPrompter struct {
	s *screen
	p prompt.Terminal
}

func (p pausingPrompter) PromptSecret(req secret.Request, checked []secret.Check, canStore bool) (string, bool, error) {
	defer p.s.pause()()
	defer p.gap()
	return p.p.PromptSecret(req, checked, canStore)
}

func (p pausingPrompter) ConfirmHostKey(q remote.HostKeyQuestion) (bool, error) {
	defer p.s.pause()()
	defer p.gap()
	return p.p.ConfirmHostKey(q)
}

// gap separates the answered prompt from the next block.
func (p pausingPrompter) gap() {
	if !p.s.quiet {
		fmt.Fprintln(term.W)
	}
}

// connector returns a connector whose prompts and warnings go through the screen.
func (s *screen) connector(t *config.Target, trust bool) *connector {
	c := newConnector(t, trust)
	c.warn, c.info = s.warn, s.info
	if c.prompter != nil {
		pp := pausingPrompter{s: s}
		c.prompter, c.confirmHK = pp, pp.ConfirmHostKey
	}
	return c
}

// connect dials with a spinner.
func (s *screen) connect(ctx context.Context, t *config.Target, trust bool) (remote.Client, *connector, error) {
	s.spin("Connecting to " + t.URL())
	c := s.connector(t, trust)
	client, err := c.dial(ctx)
	if err != nil {
		s.stop()
		return nil, nil, err
	}
	return client, c, nil
}

// targetCard is the card that says where the command goes.
func (s *screen) targetCard(sess *session, status []view.Part) string {
	t := sess.target
	return view.TargetCard(term.T, view.Target{Live: t.IsLive(), Env: envLabel(t), Name: t.Name, URL: t.URL(),
		Source: sess.project.Source, Status: status, Notes: s.notes}, term.Width)
}

// connStatus describes a connection: login and transport.
func connStatus(c remote.Client, conn *connector) []view.Part {
	th := term.T
	auth := "signed in"
	if src := conn.AuthSource(); src != "no password needed" {
		auth += " with " + src
	}
	parts := []view.Part{view.OK(th, auth)}
	if c.Plaintext() {
		parts = append(parts, view.Warn(th, c.Security()))
	} else {
		parts = append(parts, view.Muted(c.Security()))
	}
	return parts
}

// markerPart describes the deploy marker.
func markerPart(m *deploy.Marker, read bool) []view.Part {
	switch {
	case m != nil:
		return []view.Part{view.Muted("deployed " + gitdiff.Short(m.Commit) + " " + term.T.Glyphs.Sep + " " + markerSummary(m))}
	case read:
		return []view.Part{view.Muted("no deploy marker yet")}
	}
	return nil
}

// message prints a result card.
func (s *screen) message(ok bool, title string, parts ...view.Part) {
	st := term.T.Styles.CardOK
	ts := term.T.Styles.Title
	if !ok {
		st = term.T.Styles.CardFail
		ts = term.T.Styles.Fail.Bold(true)
	}
	s.print(view.Message(term.T, st, ts.Render(title), parts, term.Width))
}

// notice prints a card with a warning bar.
func (s *screen) notice(title string, parts ...view.Part) {
	s.print(view.Message(term.T, term.T.Styles.CardWarn, term.T.Styles.Title.Render(title), parts, term.Width))
}

// relPath shows a path relative to the working directory when it lies below it.
func relPath(p string) string {
	if wd, err := os.Getwd(); err == nil {
		if r, err := filepath.Rel(wd, p); err == nil && !strings.HasPrefix(r, "..") {
			return r
		}
	}
	return p
}
