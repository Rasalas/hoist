package cmd

import (
	"fmt"

	"github.com/rasalas/hoist/internal/app"
	"github.com/rasalas/hoist/internal/deploy"
	"github.com/rasalas/hoist/internal/ui/view"
)

// interactor is how this run asks a person (ADR 026): the command's inline
// review on a styled terminal, a y/N prompt on any other terminal, nobody
// with --json or without a terminal.
func (c *cli) interactor(review func(deploy.Request) (deploy.Request, error)) app.Interactor {
	switch {
	case !c.asks():
		return app.Nobody{}
	case c.ui.interactive && review != nil:
		return inlineReview{terminalPrompt{c}, review}
	}
	return terminalPrompt{c}
}

// asks reports whether a person can answer on this run's terminal.
func (c *cli) asks() bool { return c.jsonW == nil && c.ui.stdinTTY }

type terminalPrompt struct{ c *cli }

func (terminalPrompt) Review(deploy.Request) (deploy.Request, bool, error) {
	return deploy.Request{}, false, nil
}

func (p terminalPrompt) Confirm(q string) (bool, error) { return p.c.rt.YesNo(q, false) }

type inlineReview struct {
	terminalPrompt
	review func(deploy.Request) (deploy.Request, error)
}

func (r inlineReview) Review(req deploy.Request) (deploy.Request, bool, error) {
	sel, err := r.review(req)
	return sel, true, err
}

// Forced and LeftoversKept make a flow the Reporter of app.Confirm.
func (f *flow) Forced(drift []deploy.State) { f.forced(drift) }

func (f *flow) LeftoversKept(n int) {
	f.scr.notice(fmt.Sprintf("%d temp %s from an interrupted run", n, plural(n, "file")),
		view.Muted("left in place; pass --clean or run hoist clean to remove them"))
}

// noReport is the Reporter of a run whose checks cannot find drift (hoist clean).
type noReport struct{}

func (noReport) Forced([]deploy.State) {}
func (noReport) LeftoversKept(int)     {}
