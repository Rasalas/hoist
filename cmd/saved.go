package cmd

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/rasalas/hoist/internal/app"
	"github.com/rasalas/hoist/internal/config"
	"github.com/rasalas/hoist/internal/deploy"
	"github.com/rasalas/hoist/internal/gitdiff"
	"github.com/rasalas/hoist/internal/term"
	"github.com/rasalas/hoist/internal/ui/view"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

// savedPlan is a plan from the app's plan store, with the output of --plan and --apply.
type savedPlan struct{ *app.Plan }

type planOptions = app.PlanOptions

// jsonPlanRef is the plan block of --plan and --apply JSON output.
type jsonPlanRef struct {
	ID        string    `json:"id"`
	ExpiresAt time.Time `json:"expires_at"`
	Path      string    `json:"path"`
}

func addPlanApplyFlags(c *cobra.Command, plan *bool, apply *string) {
	f := c.Flags()
	f.BoolVar(plan, "plan", false, "check the server, print the plan and save it with a plan id; change nothing")
	f.StringVar(apply, "apply", "", "run the saved plan with this id; refuses if anything changed since")
}

// newSavedPlan captures an inspected op.
func newSavedPlan(command string, f *flow) (*savedPlan, error) {
	o := f.o
	p, err := f.scr.c.rt.Plans(o.sess.project.Root).New(command, o.sess.target, o.prep, f.armed)
	if err != nil {
		return nil, err
	}
	return &savedPlan{p}, nil
}

// loadPlan reads a plan for command; unknown, expired and foreign plans are usage errors.
func (c *cli) loadPlan(root, id, command string) (*savedPlan, error) {
	p, err := c.rt.Plans(root).Load(id, command)
	var pe *app.PlanError
	switch {
	case errors.As(err, &pe):
		return nil, usageErr(err)
	case err != nil:
		return nil, failure(err)
	}
	return &savedPlan{p}, nil
}

// checkTarget refuses a plan made for another target or server.
func (sp *savedPlan) checkTarget(t *config.Target) error {
	if err := sp.CheckTarget(t); err != nil {
		return usageErr(err)
	}
	return nil
}

// stale is a usage error: the local side no longer matches the plan.
func (sp *savedPlan) stale(format string, a ...any) error {
	return usagef("plan %s is out of date: %s; nothing was changed. Run --plan again.", sp.ID, fmt.Sprintf(format, a...))
}

// apply runs the inspected op if the gate finds it unchanged since the plan.
func (sp *savedPlan) apply(ctx context.Context, f *flow) error {
	f.rep.PlanID = sp.ID
	req := deploy.Request{Armed: f.armed, Force: sp.Options.Force, Clean: sp.Options.Clean, Confirm: deploy.ConfirmPlan, Plan: sp.Gate()}
	a, err := deploy.Authorize(f.o.prep, req)
	var stale *deploy.PlanStaleError
	var drift *deploy.PlanDriftError
	switch {
	case errors.As(err, &stale):
		return f.rep.done(usageErr(err))
	case errors.As(err, &drift):
		return sp.drifted(f, drift.Reason)
	}
	f.prepare()
	f.scr.print(view.PlanCard(term.T, f.card(), term.Width))
	if err != nil {
		return f.rep.done(f.gateErr(err))
	}
	f.forced(a.Forced())
	err = f.execute(ctx, a)
	if f.o.prep.Executed() {
		f.scr.c.rt.Plans(f.o.sess.project.Root).Remove(sp.Plan)
	}
	return err
}

func (sp *savedPlan) drifted(f *flow, msg string) error {
	f.rep.Result = "drift"
	f.scr.message(false, "The server changed since plan "+sp.ID, view.Bad(term.T, msg), view.Muted("nothing was changed; run --plan again to review the new state"))
	return f.rep.done(silentExit(exitDrift))
}

// savePlanFor stores an inspected op as a plan instead of running it.
func savePlanFor(f *flow, command string, pl *planned) error {
	f.prepare()
	f.scr.print(view.PlanCard(term.T, f.card(), term.Width))
	ups, dels := f.selection(nil, nil)
	if _, err := f.check(f.request(ups, dels, f.clean)); err != nil {
		return f.rep.done(err)
	}
	sp, err := newSavedPlan(command, f)
	if err != nil {
		return f.rep.done(failure(err))
	}
	if f.planOpts != nil {
		sp.Options = *f.planOpts
	}
	if pl != nil {
		sp.Options = currentOptions(pl)
		sp.Base, sp.Head = pl.baseCommit(), pl.head()
		if pl.rng == nil && pl.mode != modeAll {
			sp.Head = ""
		}
	}
	sp.Options.Force, sp.Options.Clean = f.force, f.clean
	if command == "mark" {
		sp.Commit = f.o.spec.Commit
	}
	return storePlan(f, command, sp)
}

// storePlan saves sp and prints how to apply it.
func storePlan(f *flow, command string, sp *savedPlan) error {
	if err := f.scr.c.rt.Plans(f.o.sess.project.Root).Save(sp.Plan); err != nil {
		return f.rep.done(failure(fmt.Errorf("save the plan: %w", err)))
	}
	f.o.discard()
	f.rep.Result = "planned"
	f.rep.Plan = &jsonPlanRef{ID: sp.ID, ExpiresAt: sp.ExpiresAt, Path: filepath.ToSlash(filepath.Join(config.PlansDir, sp.ID+".json"))}
	th := term.T
	if !f.scr.quiet {
		f.scr.print(view.Message(th, th.Styles.CardPlan, th.Styles.Title.Render("Plan saved "+th.Glyphs.Sep+" "+sp.ID),
			[]view.Part{view.Text("hoist " + command + " --apply " + sp.ID + targetFlag(f.o.sess)),
				view.Muted("runs exactly this plan until " + sp.ExpiresAt.Local().Format("2006-01-02 15:04") + "; it refuses if the files or the server change")},
			term.Width))
	}
	return f.rep.done(nil)
}

// targetFlag repeats -t when the plan is not for the default target.
func targetFlag(s *session) string {
	if s.cli.flags.target != "" {
		return " -t " + s.target.Name
	}
	return ""
}

func currentOptions(pl *planned) planOptions {
	return planOptions{Paths: pl.paths, Since: pl.rf.since, SinceDate: pl.rf.sinceDate, Uncommitted: pl.rf.uncommitted, All: pl.rf.all,
		WithIncludes: pl.withIncludes, Fast: pl.fast}
}

// applyConflicts rejects flags that would change a saved plan.
func applyConflicts(cmd *cobra.Command, args []string, allowed ...string) error {
	ok := map[string]bool{"apply": true, "json": true, "target": true, "config": true, "plain": true, "trust-host-key": true}
	for _, a := range allowed {
		ok[a] = true
	}
	var bad []string
	cmd.Flags().VisitAll(func(f *pflag.Flag) {
		if f.Changed && !ok[f.Name] {
			bad = append(bad, "--"+f.Name)
		}
	})
	if len(args) > 0 {
		bad = append(bad, "paths")
	}
	if len(bad) > 0 {
		return usagef("--apply runs the saved plan as it is; %s cannot change it (run --plan again instead)", strings.Join(bad, ", "))
	}
	return nil
}

// applyPush runs a plan saved by hoist push --plan.
func (c *cli) applyPush(cmd *cobra.Command, args []string, po *pushOptions) error {
	p, err := c.loadProject()
	if err != nil {
		return err
	}
	if err := applyConflicts(cmd, args); err != nil {
		return err
	}
	sp, err := c.loadPlan(p.Root, po.apply, "push")
	if err != nil {
		return err
	}
	o := sp.Options
	po.force, po.clean, po.delete = o.Force, o.Clean, sp.Armed
	if c.flags.target == "" {
		c.flags.target = sp.Target.Name
	}
	pl, err := c.newPlanned(rangeFlags{since: o.Since, sinceDate: o.SinceDate, uncommitted: o.Uncommitted, all: o.All}, o.Paths)
	if err != nil {
		return err
	}
	pl.withIncludes, pl.fast = o.WithIncludes, o.Fast
	if err := sp.checkTarget(pl.sess.target); err != nil {
		return err
	}
	if head := pl.head(); sp.Head != "" && head != sp.Head {
		return sp.stale("HEAD moved from %s to %s", gitdiff.Short(sp.Head), gitdiff.Short(head))
	}
	return c.pushRun(pl, po, sp)
}
