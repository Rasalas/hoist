package app

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"

	"github.com/rasalas/hoist/internal/config"
	"github.com/rasalas/hoist/internal/deploy"
	"github.com/rasalas/hoist/internal/meta"
	"github.com/rasalas/hoist/internal/task"
	"github.com/rasalas/hoist/internal/ui/format"
)

// TaskRunOptions are the options of hoist task run.
type TaskRunOptions struct {
	Name      string
	Yes       bool
	TrustHost bool
	Plan      bool
	Apply     string
	Changed   []string
}

// TaskRun runs one task on the server outside a deploy (ADR 043): in the
// live release on release targets, in remote_root on filephase targets.
func (a *App) TaskRun(ctx context.Context, o TaskRunOptions) error {
	p, err := a.LoadProject()
	if err != nil {
		return err
	}
	var saved *SavedPlan
	name := a.TargetName
	if o.Apply != "" {
		args := 0
		if o.Name != "" {
			args = 1
		}
		if err := applyConflicts(o.Changed, args); err != nil {
			return err
		}
		if saved, err = a.loadPlan(p.Root, o.Apply, "task run"); err != nil {
			return err
		}
		o.Name = saved.Options.Task
		if name == "" {
			name = saved.Target.Name
		}
	}
	s, err := a.session(p, name)
	if err != nil {
		return err
	}
	t := s.Target
	spec, err := task.ResolveRun(t, p.Tasks, o.Name)
	if err != nil {
		return Usage(err)
	}
	digest := taskDigest(spec)
	if saved != nil {
		if err := saved.checkTarget(t); err != nil {
			return err
		}
		if saved.ConfigDigest != digest {
			return saved.stale("task %s changed in the config", spec.Name)
		}
	}
	yes := o.Yes && !t.IsLive()
	if saved == nil {
		if err := a.confirmable("task run", t.IsLive(), yes, o.Plan, a.asks()); err != nil {
			return err
		}
	}
	rep := a.newRunReport("task run", s)
	a.header("task run", s, spec.Name)
	defer a.emit(Idle{})
	c, err := a.connect(ctx, t, o.TrustHost)
	if err != nil {
		return a.fail(rep, Failure(err))
	}
	defer c.Close()
	if !o.Plan {
		release, err := a.lockRun(ctx, s, c, "task")
		if err != nil {
			a.emit(Idle{})
			a.targetCard(s, c.status())
			return a.lockedOut(rep, err)
		}
		defer release()
	}

	marker, raw, err := meta.Store{C: c, Root: t.MetaRoot()}.ReadMarker(ctx)
	if err != nil {
		return a.fail(rep, Failure(err))
	}
	var commit, branch, id string
	if marker != nil {
		commit, branch = marker.Commit, marker.Branch
	}
	dir := t.LiveRoot()
	var rs *deploy.ReleaseState
	if t.IsReleases() {
		if rs, err = needLive(ctx, c, t, "task run"); err != nil {
			return a.fail(rep, err)
		}
		id, dir = rs.Current, meta.ReleasePath(t.MetaRoot(), rs.Current)
		if r := rs.Record; r != nil {
			commit, branch = r.Commit, r.Branch
		}
	}
	a.targetCard(s, append(c.status(), releaseStatus(rs)...))

	logs := func() string {
		_, d, err := deploy.Backups{Dir: filepath.Join(p.Root, config.LogsDir)}.Create(a.RT.Now(), t.Name)
		if err != nil {
			return ""
		}
		return d
	}
	tr := a.newTaskRun(hookSpecs{task.HookRun: {spec}}, releaseEnv(t, commit, branch, id), logs)
	tr.internal, tr.keep = a.internalTask(s, c), true
	var setup *deploy.Setup
	if t.AgentTasks() {
		ag := a.newPHPAgent(s, c, []task.Spec{spec})
		tr.useAgent(ag)
		setup = ag.setup()
	}
	run := tr.remoteTasks(c)
	op := a.newOp(s, c, "task")
	op.spec.PrevMarker = raw
	op.spec.Task = &deploy.TaskRun{Name: spec.Name, Setup: setup, Run: func(ctx context.Context) []task.Result { return run(ctx, task.HookRun, dir) }}
	if op.prep, err = deploy.PrepareTask(ctx, c, op.spec); err != nil {
		return a.fail(rep, releaseErr(t, err))
	}
	plan := taskPlan(spec, dir)
	if needsAgent([]task.Spec{spec}) {
		plan.Notes = append(plan.Notes, agentNotes(t)...)
	}
	if saved != nil {
		rep.PlanID = saved.ID
		appr, err := deploy.Authorize(op.prep, deploy.Request{Armed: true, Confirm: deploy.ConfirmPlan, Plan: saved.Gate()})
		var drift *deploy.PlanDriftError
		if errors.As(err, &drift) {
			return a.planDrifted(rep, saved, drift.Reason)
		}
		if err != nil {
			return a.fail(rep, Failure(err))
		}
		a.emit(PlanCard{Plan: plan})
		err = a.taskRunExecute(ctx, op, appr, spec, dir, rep)
		if op.prep.Executed() {
			a.RT.Plans(p.Root).Remove(saved)
		}
		return err
	}
	if o.Plan {
		a.emit(PlanCard{Plan: plan})
		f := &flow{a: a, command: "task run", o: op, rep: rep, armed: true}
		sp, err := f.newSavedPlan()
		if err != nil {
			return a.fail(rep, Failure(err))
		}
		sp.Options.Task, sp.ConfigDigest = spec.Name, digest
		return f.store(sp)
	}
	a.emit(PlanCard{Plan: plan, Asks: !yes})
	q := "Run " + spec.Name + " on " + t.Name + "?"
	if spec.Destructive {
		q = "Run " + spec.Name + " on " + t.Name + "? It may change the database."
	}
	review := Review{Verb: "Run", Target: t.Name, Env: EnvLabel(t), Plan: plan, Extra: 1,
		Ask:  func(int, int, int64) string { return q },
		Diff: func(bool, int) string { return "" }}
	req := deploy.Request{Armed: true}
	pick := func(Selection) deploy.Request { return req }
	appr, err := Confirm(ctx, op.prep, req, yes, a.Ask, review, pick, noReport{}, q)
	switch {
	case errors.Is(err, ErrDeclined):
		return a.done(rep, Silent(ExitAbort))
	case errors.Is(err, deploy.ErrUnconfirmed) || errors.Is(err, deploy.ErrYesOnLive):
		return a.done(rep, a.refuseUnconfirmed("task run", t.IsLive(), yes))
	case err != nil:
		return a.fail(rep, Failure(err))
	}
	return a.taskRunExecute(ctx, op, appr, spec, dir, rep)
}

// taskRunExecute runs the approved task and reports its result.
func (a *App) taskRunExecute(ctx context.Context, op *op, appr deploy.Approval, spec task.Spec, dir string, rep *RunReport) error {
	stop := a.held.keepAlive()
	out := deploy.Execute(ctx, appr, nil)
	stop()
	a.emit(RunEnd{})
	rep.Result, rep.Tasks = string(out.State), out.Tasks
	if out.Err != nil {
		rep.Error = out.Err.Error()
	}
	notes := taskNotes(out.Tasks)
	for _, w := range out.Warnings {
		notes = append(notes, warnNote(w))
	}
	if out.State == deploy.Complete {
		a.emit(Message{Kind: MessageOK, Title: []string{"Ran " + spec.Name, "in " + format.Duration(out.Took)}, Notes: append(notes, muted(dir))})
		return a.done(rep, nil)
	}
	if ctx.Err() != nil {
		a.emit(Message{Kind: MessageFail, Title: []string{spec.Name + " interrupted"}, Notes: append(notes, muted("the task was stopped; what it already changed stays"))})
		return a.done(rep, Silent(ExitAbort))
	}
	if out.State == deploy.Unchanged {
		// The PHP agent did not start: the task never ran.
		a.emit(Message{Kind: MessageFail, Title: []string{spec.Name + " did not run"}, Notes: append(notes, badNote(errText(out.Err)), muted("nothing changed on the server"))})
		return a.done(rep, Silent(ExitFailure))
	}
	if len(notes) == 0 && out.Err != nil {
		notes = append(notes, badNote(out.Err.Error()))
	}
	a.emit(Message{Kind: MessageFail, Title: []string{spec.Name + " failed"}, Notes: append(notes, muted("what the task already changed stays; the output is in .hoist/logs"))})
	return a.done(rep, Silent(ExitInconsistent))
}

// taskPlan is the plan card of a task run.
func taskPlan(spec task.Spec, dir string) Plan {
	pl := Plan{Title: "Task", Meta: []string{spec.Name, "in " + dir}, Flat: true}
	switch {
	case spec.Command != "":
		pl.Notes = append(pl.Notes, textNote("runs  "+spec.Command))
	case spec.Artisan != "":
		pl.Notes = append(pl.Notes, textNote("runs  artisan "+spec.Artisan+" (in the web server's PHP)"))
	case spec.PHP != "":
		pl.Notes = append(pl.Notes, textNote("runs  "+spec.PHP+" (in the web server's PHP)"))
	case spec.Builtin:
		pl.Notes = append(pl.Notes, textNote("built-in task, hoist runs it itself"))
	}
	if spec.Destructive {
		pl.Notes = append(pl.Notes, warnNote("may change the database (destructive); a rollback does not undo that"))
	}
	pl.Notes = append(pl.Notes, muted(fmt.Sprintf("timeout %s", format.Duration(spec.Timeout))))
	return pl
}

// taskDigest covers what the task runs; --apply refuses a plan when it changed.
func taskDigest(s task.Spec) string {
	raw, _ := json.Marshal(s)
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}
