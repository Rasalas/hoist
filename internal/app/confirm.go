package app

import (
	"errors"

	"github.com/rasalas/hoist/internal/deploy"
)

// Errors of Confirm besides the gate's.
var (
	ErrNoPerson = errors.New("nobody can confirm this run")
	ErrDeclined = errors.New("the run was declined")
)

// Interactor asks a person, in whatever way the audience allows: the inline
// review, a yes/no prompt, or not at all (CI, --json, agents).
type Interactor interface {
	// Review shows the plan and returns the confirmed selection.
	// ok is false when this audience has no review; Confirm asks instead.
	Review(req deploy.Request) (sel deploy.Request, ok bool, err error)
	// Confirm asks yes or no; ErrNoPerson when nobody can answer.
	Confirm(question string) (bool, error)
}

// Reporter shows what the checks before a yes/no confirmation found.
type Reporter interface {
	Forced(drift []deploy.State) // drift that --force overrides
	LeftoversKept(n int)         // temp files of interrupted runs that stay
}

// Nobody is the Interactor of a run without a terminal.
type Nobody struct{}

func (Nobody) Review(deploy.Request) (deploy.Request, bool, error) { return deploy.Request{}, false, nil }
func (Nobody) Confirm(string) (bool, error)                         { return false, ErrNoPerson }

// Confirm turns a prepared run into an approval. --yes (yes) skips asking;
// otherwise the interactor reviews or asks question. Without anyone to ask,
// the gate decides, which refuses unless a saved plan confirmed the run.
func Confirm(p *deploy.Prepared, req deploy.Request, yes bool, ix Interactor, rep Reporter, question string) (deploy.Approval, error) {
	if !yes {
		sel, ok, err := ix.Review(req)
		if err != nil {
			return deploy.Approval{}, err
		}
		if ok {
			sel.Confirm = deploy.ConfirmInteractive
			return deploy.Authorize(p, sel)
		}
	}
	ch, err := p.Check(req)
	if err != nil {
		return deploy.Approval{}, err
	}
	rep.Forced(ch.Forced)
	if n := len(p.Leftovers()); n > 0 && !req.Clean {
		rep.LeftoversKept(n)
	}
	if yes {
		req.Confirm = deploy.ConfirmYes
		return deploy.Authorize(p, req)
	}
	switch ok, err := ix.Confirm(question); {
	case errors.Is(err, ErrNoPerson):
	case err != nil:
		return deploy.Approval{}, err
	case !ok:
		return deploy.Approval{}, ErrDeclined
	default:
		req.Confirm = deploy.ConfirmInteractive
	}
	return deploy.Authorize(p, req)
}
