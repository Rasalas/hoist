package presenter

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/rasalas/hoist/internal/app"
	"github.com/rasalas/hoist/internal/remote"
	"github.com/rasalas/hoist/internal/secret"
	"github.com/rasalas/hoist/internal/ui/prompt"
	"github.com/rasalas/hoist/internal/ui/theme"
	"github.com/rasalas/hoist/internal/ui/tui"
	"github.com/rasalas/hoist/internal/ui/view"
)

// interactorFor picks how a run asks (ADR 026): the inline review on an
// interactive terminal, line prompts on any other terminal, nobody without one.
func interactorFor(au Audience, th theme.Theme, h *human, rt *app.Runtime) app.Interactor {
	if !au.StdinTTY {
		return app.Nobody{}
	}
	p := &terminal{rt: rt, th: th, h: h}
	if au.Interactive && h != nil {
		return &inline{terminal: p}
	}
	return p
}

// terminal asks with line prompts; pickers still use the navigator.
type terminal struct {
	rt *app.Runtime
	th theme.Theme
	h  *human // nil for porcelain
}

// cancel marks esc and ctrl+c at a prompt as app.ErrCancelled.
func cancel(err error) error {
	if errors.Is(err, prompt.ErrInterrupted) || errors.Is(err, tui.ErrCancelled) {
		return app.Cancelled(err)
	}
	return err
}

func (t *terminal) pause() func() {
	if t.h == nil {
		return func() {}
	}
	t.h.mu.Lock()
	defer t.h.mu.Unlock()
	return t.h.pause()
}

func (t *terminal) out() io.Writer { return t.rt.Stdout }

// gap separates an answered prompt from the next block.
func (t *terminal) gap() { fmt.Fprintln(t.out()) }

func (t *terminal) width() int {
	if t.h != nil {
		return t.h.width
	}
	return 0
}

func (t *terminal) height() int {
	if t.h != nil {
		return t.h.height()
	}
	return 0
}

// Review offers no review except a choice between two buttons, asked as
// "[u]pload, [e]dit again or [q]uit?" (hoist edit).
func (t *terminal) Review(ctx context.Context, r app.Review) (app.Selection, bool, error) {
	if r.Alt == "" {
		return app.Selection{}, false, nil
	}
	verb, alt := strings.ToLower(r.Verb), strings.ToLower(r.Alt)
	q := fmt.Sprintf("[%s]%s, [%s]%s or [q]uit? ", verb[:1], verb[1:], r.AltKey, alt[len(r.AltKey):])
	a, err := t.Ask(ctx, q)
	if err != nil {
		return app.Selection{}, true, app.Cancelled(err)
	}
	switch strings.ToLower(a) {
	case verb[:1], verb:
		return app.Selection{}, true, nil
	case r.AltKey, strings.Fields(alt)[0]:
		return app.Selection{Alt: true}, true, nil
	}
	return app.Selection{}, true, app.ErrCancelled
}

func (t *terminal) YesNo(q string, def bool) (bool, error) {
	defer t.pause()()
	ok, err := t.rt.YesNo(q, def)
	return ok, cancel(err)
}

// Ask reads a line and gives up when ctx ends.
func (t *terminal) Ask(ctx context.Context, q string) (string, error) {
	type answer struct {
		s   string
		err error
	}
	defer t.pause()()
	ch := make(chan answer, 1)
	go func() {
		s, err := t.rt.Line(q)
		ch <- answer{s, err}
	}()
	select {
	case a := <-ch:
		return a.s, cancel(a.err)
	case <-ctx.Done():
		fmt.Fprintln(t.rt.Stderr)
		return "", ctx.Err()
	}
}

func (t *terminal) pickerInput(p app.Pick) tui.PickerInput {
	th := t.th
	in := tui.PickerInput{Theme: th, Mode: tui.PickMode(p.Mode), Title: p.Title, Start: p.Start, Target: p.Target, Live: p.Live, List: p.List}
	if p.Mkdir != nil {
		in.Mkdir = func(dir string) (string, error) {
			id, err := p.Mkdir(dir)
			if err != nil {
				return "", err
			}
			return fmt.Sprintf("Created %s %s hoist rollback %s removes it while empty", dir, th.Glyphs.Sep, id), nil
		}
	}
	return in
}

// Pick runs the navigator and prints a gap below it.
func (t *terminal) Pick(ctx context.Context, p app.Pick) (string, error) {
	defer t.pause()()
	path, err := tui.RunPicker(ctx, t.pickerInput(p), t.width(), t.height())
	t.gap()
	return path, cancel(err)
}

func (t *terminal) Browse(ctx context.Context, b app.Browse) error {
	in := t.pickerInput(b.Pick)
	in.Mode = tui.Browse
	in.LocalPath, in.Download, in.Edit = b.LocalPath, b.Download, b.Edit
	_, err := tui.RunPicker(ctx, in, t.width(), t.height())
	return cancel(err)
}

// Choose runs the menu, which leaves nothing on the screen.
func (t *terminal) Choose(ctx context.Context, m app.Menu) (int, error) {
	defer t.pause()()
	in := tui.MenuInput{Theme: t.th, Title: m.Title, Start: m.Start, Enter: m.Enter, Leave: m.Leave}
	if m.Header != nil {
		in.Command, in.Context = m.Header.Command, sep(t.th, m.Header.Context)
	}
	for _, r := range m.Rows {
		in.Rows = append(in.Rows, tui.MenuRow(r))
	}
	i, err := tui.RunMenu(ctx, in, t.width(), t.height())
	return i, cancel(err)
}

func (t *terminal) Secrets() app.Secrets {
	if t.rt.Secrets == nil {
		return nil
	}
	return secrets{t}
}

// secrets stops the live region while a password or host key is asked.
type secrets struct{ t *terminal }

func (s secrets) PromptSecret(req secret.Request, checked []secret.Check, canStore bool) (string, bool, error) {
	defer s.t.pause()()
	defer s.gap()
	v, store, err := s.t.rt.Secrets.PromptSecret(req, checked, canStore)
	return v, store, cancel(err)
}

func (s secrets) ConfirmHostKey(q remote.HostKeyQuestion) (bool, error) {
	defer s.t.pause()()
	defer s.gap()
	ok, err := s.t.rt.Secrets.ConfirmHostKey(q)
	return ok, cancel(err)
}

// gap follows a prompt on presenters that print cards.
func (s secrets) gap() {
	if s.t.h != nil {
		s.t.gap()
	}
}

// inline reviews in the plan card itself and prints the card again as the
// record when the review ends.
type inline struct{ *terminal }

func (i *inline) Review(ctx context.Context, r app.Review) (app.Selection, bool, error) {
	th, w := i.th, i.width()
	in := tui.ReviewInput{Theme: th, Verb: r.Verb, Target: r.Target, Env: r.Env, Plan: viewPlan(th, r.Plan, w-1),
		Armed: r.Armed, Force: r.Force, AllowConflicts: r.AllowConflicts, Leftovers: r.Leftovers, Clean: r.Clean, Ask: r.Ask, Diff: r.Diff, Extra: r.Extra,
		Alt: r.Alt, AltKey: r.AltKey, Whole: r.WholeRelease, MassDelete: r.MassDelete}
	if r.Pull != nil {
		in.Pull = func(n int) tui.PullResult {
			row := r.Pull(n)
			return tui.PullResult{File: viewFile(row.File), Conflict: row.Conflict, Err: row.Err}
		}
	}
	if r.Card != nil {
		in.Card = func(files, deletes []bool, massOK bool) view.Plan {
			return viewPlan(th, r.Card(app.Selection{Files: files, Deletes: deletes, AllowMassDelete: massOK}), w-1)
		}
	}
	res, err := tui.RunReview(ctx, in, w, i.height())
	fmt.Fprintln(i.out(), res.Record)
	i.gap()
	if err != nil {
		return app.Selection{}, true, cancel(err)
	}
	return app.Selection{Files: res.Files, Deletes: res.Deletes, Clean: res.Clean, Alt: res.Alt, Conflict: res.Conflict,
		AllowMassDelete: res.AllowMassDelete}, true, nil
}
