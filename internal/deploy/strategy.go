package deploy

import (
	"context"
	"fmt"

	"github.com/rasalas/hoist/internal/remote"
)

// Strategy is how a run reaches the server (ADR 027). The gate stays in
// front of every strategy: Prepare inspects through it, Execute hands it
// only jobs built from an Approval, and rollback asks the strategy that
// made a backup how to undo it.
type Strategy interface {
	Name() string
	// Prepare inspects the server for spec and backs up into backupDir
	// what the run would replace or delete.
	Prepare(ctx context.Context, c remote.Client, spec Spec, backupDir string, progress func(done, total int)) (*Inspection, error)
	// Execute runs an approved job; it must refuse one that is not Approved.
	Execute(ctx context.Context, c remote.Client, job *Job, on func(Event)) Outcome
	// PlanRollback turns a backup this strategy made into the run that undoes it.
	PlanRollback(m *Manifest, dir string) (RollbackPlan, error)
}

// FilePhaseName names the two-phase file upload, the strategy of every
// FTP, FTPS and SFTP target so far.
const FilePhaseName = "filephase"

// FilePhase uploads every file to a temp name next to its target, then
// renames them into place, deletes and writes the marker (ADR 011).
type FilePhase struct{}

func (FilePhase) Name() string { return FilePhaseName }

func (FilePhase) Prepare(ctx context.Context, c remote.Client, spec Spec, backupDir string, progress func(done, total int)) (*Inspection, error) {
	items := append(append([]Item{}, spec.Uploads...), spec.Deletes...)
	in, err := Inspect(ctx, c, spec.RemoteRoot, items, withPulled(spec), backupDir, progress)
	if err != nil {
		return nil, err
	}
	return in, in.pairCaseTwins(ctx, c, spec, backupDir)
}

func (FilePhase) Execute(ctx context.Context, c remote.Client, job *Job, on func(Event)) Outcome {
	if !job.Approved() {
		return Outcome{State: Unchanged, Err: ErrNotApproved}
	}
	return execute(ctx, c, job, on)
}

func (FilePhase) PlanRollback(m *Manifest, dir string) (RollbackPlan, error) {
	return planRollback(m, dir)
}

// withPulled adds what hoist pull merged to each expectation of spec.Base.
func withPulled(spec Spec) BaseFunc {
	if spec.Base == nil || len(spec.Pulled) == 0 {
		return spec.Base
	}
	return func(it Item) (Expect, error) {
		e, err := spec.Base(it)
		e.setPulled(spec, it.Rel)
		return e, err
	}
}

func (e *Expect) setPulled(spec Spec, rel string) {
	if e.Pulled = spec.Pulled[rel]; e.Pulled != "" && spec.PulledCopy != nil {
		sum := e.Pulled
		e.pulledCopy = func() ([]byte, bool) { return spec.PulledCopy(sum) }
	}
}

// WholeRelease is implemented by strategies that replace the whole live
// tree at once: no per-file selection, deletes are implied and there is no
// include manifest (ADR 039).
type WholeRelease interface {
	WholeRelease() bool
}

// IsWholeRelease reports whether s deploys whole releases.
func IsWholeRelease(s Strategy) bool {
	w, ok := s.(WholeRelease)
	return ok && w.WholeRelease()
}

// StrategyOf returns the strategy that made a backup, among known.
func StrategyOf(m *Manifest, known ...Strategy) (Strategy, error) {
	name := m.Strategy
	if name == "" {
		name = FilePhaseName
	}
	for _, s := range append(known, FilePhase{}, Releases{}) {
		if s.Name() == name {
			return s, nil
		}
	}
	return nil, fmt.Errorf("backup %s was made by deploy strategy %q, which this hoist does not know", m.ID, name)
}
