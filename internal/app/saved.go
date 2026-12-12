package app

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"

	"github.com/rasalas/hoist/internal/config"
	"github.com/rasalas/hoist/internal/deploy"
)

// loadPlan reads a plan for command; unknown, expired and foreign plans are usage errors.
func (a *App) loadPlan(root, id, command string) (*SavedPlan, error) {
	p, err := a.RT.Plans(root).Load(id, command)
	var pe *PlanError
	switch {
	case errors.As(err, &pe):
		return nil, Usage(err)
	case err != nil:
		return nil, Failure(err)
	}
	return p, nil
}

// checkTarget refuses a plan made for another target or server.
func (p *SavedPlan) checkTarget(t *config.Target) error {
	if err := p.CheckTarget(t); err != nil {
		return Usage(err)
	}
	return nil
}

// stale is a usage error: the local side no longer matches the plan.
func (p *SavedPlan) stale(format string, a ...any) error {
	return Usagef("plan %s is out of date: %s; nothing was changed. Run --plan again.", p.ID, fmt.Sprintf(format, a...))
}

// apply runs the inspected op if the gate finds it unchanged since the plan.
func (p *SavedPlan) apply(ctx context.Context, f *flow) error {
	f.rep.PlanID = p.ID
	req := deploy.Request{Armed: f.armed, Force: p.Options.Force, Clean: p.Options.Clean, AllowRisky: p.Options.AllowRisky, AllowMassDelete: p.Options.AllowMassDelete,
		AllowConflicts: p.Options.AllowConflicts, Confirm: deploy.ConfirmPlan, Plan: p.Gate()}
	appr, err := deploy.Authorize(f.o.prep, req)
	var stale *deploy.PlanStaleError
	var drift *deploy.PlanDriftError
	switch {
	case errors.As(err, &stale):
		return f.finish(Usage(err))
	case errors.As(err, &drift):
		return f.a.planDrifted(f.rep, p, drift.Reason)
	}
	f.prepare()
	f.printPlan()
	if err != nil {
		return f.finish(f.gateErr(err))
	}
	f.Forced(appr.Forced())
	err = f.execute(ctx, appr)
	if f.o.prep.Executed() {
		f.a.RT.Plans(f.o.sess.Project.Root).Remove(p)
	}
	return err
}

// planDrifted reports a server that changed since the plan (exit 3).
func (a *App) planDrifted(rep *RunReport, p *SavedPlan, msg string) error {
	rep.Result = "drift"
	a.emit(Message{Kind: MessageFail, Title: []string{"The server changed since plan " + p.ID},
		Notes: []Note{badNote(msg), muted("nothing was changed; run --plan again to review the new state")}})
	return a.done(rep, Silent(ExitDrift))
}

// savePlan stores an inspected op as a plan instead of running it.
func (f *flow) savePlan(pl *planned) error {
	f.prepare()
	f.printPlan()
	ups, dels := f.selection(nil, nil)
	if _, err := f.check(f.request(ups, dels, f.clean)); err != nil {
		return f.finish(err)
	}
	sp, err := f.newSavedPlan()
	if err != nil {
		return f.finish(Failure(err))
	}
	if f.planOpts != nil {
		sp.Options = *f.planOpts
	}
	if pl != nil {
		sp.Options = pl.options()
		sp.Base, sp.Head = pl.baseCommit(), pl.head()
		if pl.rng == nil && pl.mode != modeAll {
			sp.Head = ""
		}
	}
	sp.Options.Force, sp.Options.Clean, sp.Options.AllowRisky = f.force, f.clean, f.allowRisky
	if f.o.spec.DeleteLimit != nil {
		sp.Options.AllowMassDelete = f.allowMassDelete
	}
	sp.Options.AllowConflicts = f.allowConflicts
	if f.command == "mark" {
		sp.Commit = f.o.spec.Commit
	}
	if f.saved != nil {
		f.saved(sp)
	}
	return f.store(sp)
}

// newSavedPlan captures the inspected op.
func (f *flow) newSavedPlan() (*SavedPlan, error) {
	o := f.o
	return f.a.RT.Plans(o.sess.Project.Root).New(f.command, o.sess.Target, o.prep, f.armed)
}

// store saves sp and reports how to apply it.
func (f *flow) store(sp *SavedPlan) error {
	if err := f.a.RT.Plans(f.o.sess.Project.Root).Save(sp); err != nil {
		return f.finish(Failure(fmt.Errorf("save the plan: %w", err)))
	}
	f.o.discard()
	f.rep.Result = "planned"
	f.rep.Saved = &SavedRef{ID: sp.ID, ExpiresAt: sp.ExpiresAt, Path: filepath.ToSlash(filepath.Join(config.PlansDir, sp.ID+".json"))}
	f.a.emit(Message{Kind: MessagePlan, Title: []string{"Plan saved", sp.ID},
		Notes: []Note{textNote("hoist " + f.command + " --apply " + sp.ID + f.a.targetFlag(f.o.sess)),
			muted("runs exactly this plan until " + sp.ExpiresAt.Local().Format("2006-01-02 15:04") + "; it refuses if the files or the server change")}})
	return f.finish(nil)
}

// targetFlag repeats -t when the plan is not for the default target.
func (a *App) targetFlag(s *Session) string {
	if a.TargetName != "" {
		return " -t " + s.Target.Name
	}
	return ""
}

// options are the flags that shaped a push plan.
func (pl *planned) options() PlanOptions {
	return PlanOptions{Paths: pl.paths, Since: pl.rf.Since, SinceDate: pl.rf.SinceDate, Uncommitted: pl.rf.Uncommitted, All: pl.rf.All,
		NoIncludes: pl.noIncludes, Fast: pl.fast}
}
