package app

import (
	"context"
	"errors"
	"fmt"

	"github.com/rasalas/hoist/internal/deploy"
	"github.com/rasalas/hoist/internal/remote"
	"github.com/rasalas/hoist/internal/secret"
)

// Errors of the Interactor and of Confirm besides the gate's.
var (
	ErrNoPerson = errors.New("nobody can confirm this run")
	ErrDeclined = errors.New("the run was declined")
	// ErrPullConflict ends a review in which p left conflict markers in a file.
	ErrPullConflict = errors.New("a merge in the review left conflicts")
)

// Interactor asks a person, in whatever way the audience allows: the inline
// review, yes/no prompts, or not at all (CI, --json, agents). Presenters
// implement it next to their Output so prompts and live output take turns.
type Interactor interface {
	// Review shows the plan for selection and confirmation; ok is false
	// when this audience has no review, and Confirm asks yes or no instead.
	Review(ctx context.Context, r Review) (sel Selection, ok bool, err error)
	// YesNo asks a question; ErrNoPerson when nobody can answer.
	YesNo(question string, def bool) (bool, error)
	// Ask reads a line; ErrNoPerson when nobody can answer. It gives up when ctx ends.
	Ask(ctx context.Context, question string) (string, error)
	// Pick lets the person choose a remote file or folder.
	Pick(ctx context.Context, p Pick) (string, error)
	// Browse runs the remote navigator until the person leaves it.
	Browse(ctx context.Context, b Browse) error
	// Choose shows a menu and returns the chosen row, -1 for esc.
	Choose(ctx context.Context, m Menu) (int, error)
	// Secrets asks for passwords and host keys while connecting; nil when nobody can.
	Secrets() Secrets
}

// Secrets answers what connecting needs from a person.
type Secrets interface {
	secret.Prompter
	ConfirmHostKey(q remote.HostKeyQuestion) (bool, error)
}

// Review is the confirmation of a plan.
type Review struct {
	Verb   string // primary button: "Upload", "Roll back", "Restore"
	Target string
	Env    string
	Plan   Plan
	Armed  bool // deletes start selected
	Force  bool
	// AllowConflicts: rows with conflict markers do not block (ADR 058).
	AllowConflicts bool
	Leftovers      int // temp files of an interrupted run next to the items
	Clean          bool
	// Ask phrases the question for a selection.
	Ask func(files, deletes int, size int64) string
	// Diff returns the unified diff of an upload (del false) or delete.
	Diff  func(del bool, i int) string
	Extra int // changes that are not rows (folders, the marker)
	// Alt is an optional second button ("Edit again") chosen with AltKey.
	Alt, AltKey string
	// WholeRelease: the plan runs as a whole; rows cannot be toggled (ADR 039).
	WholeRelease bool
	// Pull merges the server's change into upload i's local file (hoist pull
	// for one row, ADR 045); nil when the run offers no merge.
	Pull func(i int) PullRow
	// MassDelete names unusually many deletes in a selection, "" when there
	// are not; confirming them takes an extra step (ADR 047).
	MassDelete func(deletes []bool) string
	// Card returns the plan with the meta line and notes for a selection; nil
	// when they do not depend on it.
	Card func(Selection) Plan
}

// PullRow is what a merge in the review did to an upload.
type PullRow struct {
	File     File // the row after a clean merge
	Conflict bool // conflict markers written; the run stops
	Err      string
}

// Selection is what the person confirmed in a review.
type Selection struct {
	Files   []bool // per upload
	Deletes []bool
	Clean   bool
	Alt     bool // the Alt button was chosen
	// Conflict: a merge left conflict markers; nothing runs.
	Conflict bool
	// AllowMassDelete: the person confirmed unusually many deletes.
	AllowMassDelete bool
}

// PickMode says what a picker looks for.
type PickMode int

const (
	PickDir PickMode = iota
	PickFile
)

// Pick configures the remote picker.
type Pick struct {
	Mode   PickMode
	Title  string
	Start  string
	Target string
	Live   bool
	List   func(dir string) ([]remote.Entry, error)
	// Mkdir creates a folder through the gate and returns a note; nil hides it.
	Mkdir func(dir string) (string, error)
}

// Browse configures the remote navigator of hoist browse.
type Browse struct {
	Pick
	LocalPath func(remotePath string) string
	Download  func(e remote.Entry, dest string) (string, error)
	Edit      func(remotePath string) (string, error)
}

// Menu is a list to choose one row from (hoist demo).
type Menu struct {
	Header *Header // drawn with the menu and gone with it
	Title  string
	Rows   []MenuRow
	Start  int // the row under the cursor at first
	// Enter and Leave say what those keys do: "start", "leave".
	Enter, Leave string
}

// MenuRow is one choice.
type MenuRow struct {
	Group   string // heading above the first row that has it
	Gap     bool   // the row starts a block of its own
	Text    string
	Command string // the command behind it
	About   string // shown while the cursor is on the row
}

// Nobody is the Interactor of a run without a terminal.
type Nobody struct{}

func (Nobody) Review(context.Context, Review) (Selection, bool, error) {
	return Selection{}, false, nil
}
func (Nobody) YesNo(string, bool) (bool, error)            { return false, ErrNoPerson }
func (Nobody) Ask(context.Context, string) (string, error) { return "", ErrNoPerson }
func (Nobody) Pick(context.Context, Pick) (string, error)  { return "", ErrNoPerson }
func (Nobody) Browse(context.Context, Browse) error        { return ErrNoPerson }
func (Nobody) Choose(context.Context, Menu) (int, error)   { return -1, ErrNoPerson }
func (Nobody) Secrets() Secrets                            { return nil }

// Reporter shows what the checks before a yes/no confirmation found.
type Reporter interface {
	Forced(drift []deploy.State) // drift that --force overrides
	LeftoversKept(n int)         // temp files of interrupted runs that stay
}

// Confirm turns a prepared run into an approval. --yes (yes) skips asking;
// otherwise the interactor reviews r (pick turns its selection into a
// request) or asks question. Without anyone to ask, the gate decides, which
// refuses unless a saved plan confirmed the run.
func Confirm(ctx context.Context, p *deploy.Prepared, req deploy.Request, yes bool, ix Interactor, r Review, pick func(Selection) deploy.Request, rep Reporter, question string) (deploy.Approval, error) {
	if !yes {
		sel, ok, err := ix.Review(ctx, r)
		if err != nil {
			return deploy.Approval{}, err
		}
		if sel.Conflict {
			return deploy.Approval{}, ErrPullConflict
		}
		if ok {
			chosen := pick(sel)
			chosen.Confirm = deploy.ConfirmInteractive
			return deploy.Authorize(p, chosen)
		}
	}
	ch, err := p.Check(req)
	var me *deploy.MassDeleteError
	if errors.As(err, &me) && !yes {
		// Line prompts confirm unusually many deletes with a question of their own.
		switch ok, qerr := ix.YesNo(fmt.Sprintf("Delete %s? That is unusually many", me.Describe()), false); {
		case errors.Is(qerr, ErrNoPerson):
			return deploy.Approval{}, err
		case qerr != nil:
			return deploy.Approval{}, qerr
		case !ok:
			return deploy.Approval{}, ErrDeclined
		}
		req.AllowMassDelete = true
		ch, err = p.Check(req)
	}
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
	switch ok, err := ix.YesNo(question, false); {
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
