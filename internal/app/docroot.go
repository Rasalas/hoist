package app

import (
	"context"
	"errors"
	"fmt"
	"path"
	"path/filepath"
	"strings"

	"github.com/rasalas/hoist/internal/config"
	"github.com/rasalas/hoist/internal/deploy"
	"github.com/rasalas/hoist/internal/meta"
	"github.com/rasalas/hoist/internal/remote"
	"github.com/rasalas/hoist/internal/ui/format"
)

// DocrootOptions are the flags of hoist docroot.
type DocrootOptions struct {
	Yes       bool
	TrustHost bool
	Plan      bool
	Apply     string
	Changed   []string
}

// Docroot replaces the target's fixed web folder by a link to the live
// release, once (ADR 041). The old folder is kept next to it.
func (a *App) Docroot(ctx context.Context, o DocrootOptions) error {
	p, err := a.LoadProject()
	if err != nil {
		return err
	}
	var saved *SavedPlan
	name := a.TargetName
	if o.Apply != "" {
		if err := applyConflicts(o.Changed, 0); err != nil {
			return err
		}
		if saved, err = a.loadPlan(p.Root, o.Apply, "docroot"); err != nil {
			return err
		}
		if name == "" {
			name = saved.Target.Name
		}
	}
	s, err := a.session(p, name)
	if err != nil {
		return err
	}
	t := s.Target
	switch {
	case !t.IsReleases():
		return Usagef("hoist docroot links a web folder to the live release; target %s deploys in place", t.Name)
	case t.Docroot == "":
		return Usagef("target %s has no docroot; set docroot to the folder the web server serves, like docroot = \"~/public_html\"", t.Name)
	}
	if saved != nil {
		if err := saved.checkTarget(t); err != nil {
			return err
		}
	} else if err := a.confirmable("docroot", t.IsLive(), o.Yes, o.Plan, a.asks()); err != nil {
		return err
	}
	rep := a.newRunReport("docroot", s)
	a.header("docroot", s)
	defer a.emit(Idle{})
	c, err := a.connect(ctx, t, o.TrustHost)
	if err != nil {
		return a.fail(rep, Failure(err))
	}
	defer c.Close()
	if !o.Plan {
		release, err := a.lockRun(ctx, s, c, "docroot")
		if err != nil {
			a.emit(Idle{})
			a.targetCard(s, c.status())
			return a.lockedOut(rep, err)
		}
		defer release()
	}
	rs, err := needLive(ctx, c, t, "docroot")
	if err != nil {
		return a.fail(rep, err)
	}
	a.targetCard(s, append(c.status(), releaseStatus(rs)...))
	d := &deploy.DocrootChange{Path: t.DocrootPath(), Link: docrootLink(t, c)}
	d.Aside = meta.DocrootAside(d.Path, meta.NewRunID())
	op := a.newOp(s, c, deploy.KindDocroot)
	op.spec.Docroot = d
	op.prep, err = deploy.PrepareDocroot(ctx, c, op.spec)
	var de *deploy.DocrootError
	switch {
	case errors.As(err, &de):
		if st, _ := deploy.ReadDocroot(ctx, c, d.Path); st.Kind == deploy.DocrootLink && st.Target == d.Link {
			a.emit(Message{Kind: MessageOK, Title: []string{"Docroot " + t.Docroot + " already links to the live release"}, Notes: []Note{muted(t.Docroot + " → " + d.Link)}})
			rep.Result = "unchanged"
			return a.done(rep, nil)
		}
		return a.fail(rep, Usagef("%v; hoist changed nothing", err))
	case err != nil:
		return a.fail(rep, Failure(err))
	}
	plan := a.docrootPlan(ctx, c, t, d, rs.Current)
	if saved != nil {
		rep.PlanID = saved.ID
		appr, err := deploy.Authorize(op.prep, deploy.Request{Armed: true, Confirm: deploy.ConfirmPlan, Plan: saved.Gate()})
		var drift *deploy.PlanDriftError
		if errors.As(err, &drift) {
			op.discard()
			return a.planDrifted(rep, saved, drift.Reason)
		}
		if err != nil {
			op.discard()
			return a.fail(rep, Failure(err))
		}
		a.emit(PlanCard{Plan: plan})
		err = a.docrootExecute(ctx, op, appr, rep, nil)
		if op.prep.Executed() {
			a.RT.Plans(p.Root).Remove(saved)
		}
		return err
	}
	a.emit(PlanCard{Plan: plan})
	if o.Plan {
		f := &flow{a: a, command: "docroot", o: op, rep: rep, armed: true}
		sp, err := f.newSavedPlan()
		if err != nil {
			return a.fail(rep, Failure(err))
		}
		return f.store(sp)
	}
	q := "Replace " + t.Docroot + " by a link to the live release on " + t.Name + "?"
	appr, err := a.confirmDocroot(ctx, "docroot", op, t, plan, o.Yes, "Link", q)
	if err != nil {
		op.discard()
		return a.done(rep, err)
	}
	return a.docrootExecute(ctx, op, appr, rep, nil)
}

// confirmDocroot asks to run a docroot change.
func (a *App) confirmDocroot(ctx context.Context, command string, op *op, t *config.Target, plan Plan, yes bool, verb, q string) (deploy.Approval, error) {
	yes = yes && !t.IsLive()
	review := Review{Verb: verb, Target: t.Name, Env: EnvLabel(t), Plan: plan, Extra: 1,
		Ask:  func(int, int, int64) string { return q },
		Diff: func(bool, int) string { return "" }}
	req := deploy.Request{Armed: true}
	appr, err := Confirm(ctx, op.prep, req, yes, a.Ask, review, func(Selection) deploy.Request { return req }, noReport{}, q)
	switch {
	case errors.Is(err, ErrDeclined):
		return appr, Silent(ExitAbort)
	case errors.Is(err, deploy.ErrUnconfirmed) || errors.Is(err, deploy.ErrYesOnLive):
		return appr, a.refuseUnconfirmed(command, t.IsLive(), yes)
	case err != nil:
		return appr, Failure(err)
	}
	return appr, nil
}

// docrootExecute runs an approved docroot change and reports it; done runs
// after a complete change (rollback marks the backup it undid).
func (a *App) docrootExecute(ctx context.Context, op *op, appr deploy.Approval, rep *RunReport, done func(id string)) error {
	t, d := op.sess.Target, op.spec.Docroot
	a.emit(Busy{Text: "Switching " + t.Docroot})
	out := deploy.Execute(ctx, appr, nil)
	a.emit(Idle{})
	rep.Result = string(out.State)
	if out.Err != nil {
		rep.Error = out.Err.Error()
	}
	rep.Warnings = append(rep.Warnings, out.Warnings...)
	id := op.prep.BackupID()
	var notes []Note
	for _, e := range out.RestoreErrs {
		notes = append(notes, badNote(e.Error()))
		rep.RestoreErrors = append(rep.RestoreErrors, e.Error())
	}
	for _, w := range out.Warnings {
		notes = append(notes, warnNote(w))
	}
	switch out.State {
	case deploy.Complete:
		if done != nil {
			done(id)
		}
		if d.Revert {
			if d.Aside != "" {
				notes = append(notes, okNote(d.Aside+" moved back"))
			}
			a.emit(Message{Kind: MessageOK, Title: []string{"Docroot " + t.Docroot + " is a folder again", "in " + format.Duration(out.Took)}, Notes: notes})
			return a.done(rep, nil)
		}
		if d.Aside != "" {
			notes = append(notes, muted("the old folder is kept as "+d.Aside+"; hoist clean removes it once you no longer need it"))
		}
		notes = append(notes, muted("backup "+id, "undo with hoist rollback "+id))
		a.emit(Message{Kind: MessageOK, Title: []string{"Docroot " + t.Docroot + " serves the live release", "in " + format.Duration(out.Took)}, Notes: append([]Note{okNote(t.Docroot + " → " + d.Link)}, notes...)})
		return a.done(rep, nil)
	case deploy.Inconsistent:
		notes = append([]Note{badNote(out.Err.Error())}, notes...)
		notes = append(notes, textNote("check "+t.Docroot+" on the server: the site may not be served"))
		a.emit(Message{Kind: MessageFail, Title: []string{"Docroot " + t.Docroot + " is in an unknown state"}, Notes: notes})
		return a.done(rep, Silent(ExitInconsistent))
	}
	notes = append([]Note{badNote(out.Err.Error())}, notes...)
	a.emit(Message{Kind: MessageFail, Title: []string{"Docroot " + t.Docroot + " unchanged"}, Notes: append(notes, muted("hoist changed nothing"))})
	return a.done(rep, Failure(out.Err))
}

// docrootPlan describes the change: what the web server serves before and after.
func (a *App) docrootPlan(ctx context.Context, c remote.Client, t *config.Target, d *deploy.DocrootChange, current string) Plan {
	pl := Plan{Title: "Docroot", Meta: []string{t.Docroot}, Flat: true}
	if d.Aside == "" {
		pl.Meta = append(pl.Meta, "missing")
		pl.Notes = append(pl.Notes, textNote("becomes a link to "+d.Link))
	} else {
		old, _ := c.List(ctx, d.Path)
		pl.Meta = append(pl.Meta, fmt.Sprintf("folder, %d %s", len(old), plural(len(old), "entry", "entries")))
		pl.Notes = append(pl.Notes, textNote("becomes a link to "+d.Link),
			textNote("the folder is renamed to "+d.Aside+", not deleted"))
		have := map[string]bool{}
		if web, err := c.List(ctx, t.WebRoot()); err == nil {
			for _, e := range web {
				have[e.Name] = true
			}
		}
		var gone []string
		for _, e := range old {
			if !have[e.Name] {
				n := e.Name
				if e.IsDir {
					n += "/"
				}
				gone = append(gone, n)
			}
		}
		if len(gone) > 0 {
			shown := gone
			if len(shown) > 8 {
				shown = append(shown[:8:8], fmt.Sprintf("and %d more", len(gone)-8))
			}
			pl.Notes = append(pl.Notes, warnNote("not in the live release, no longer served: "+strings.Join(shown, ", ")),
				muted("files the site writes (uploads) belong in shared paths; copy them to shared/ first"))
		}
	}
	pl.Notes = append(pl.Notes, muted("serves release "+current+" now, and each new release once it is live"),
		muted("between two renames the docroot is missing for an instant"),
		muted("the result names a backup; hoist rollback <backup id> puts the folder back"))
	return pl
}

// docrootLink is what the docroot link points at: relative when both paths
// are relative to the same folder, absolute otherwise.
func docrootLink(t *config.Target, c remote.Client) string {
	web, d := path.Clean(t.WebRoot()), t.DocrootPath()
	if path.IsAbs(web) == path.IsAbs(d) {
		return relPath(path.Dir(d), web)
	}
	if path.IsAbs(web) {
		return web
	}
	return path.Join(remote.Home(c), web)
}

// relPath is target relative to dir; both are clean and alike absolute or relative.
func relPath(dir, target string) string {
	split := func(p string) []string {
		p = strings.Trim(p, "/")
		if p == "" || p == "." {
			return nil
		}
		return strings.Split(p, "/")
	}
	ds, ts := split(dir), split(target)
	i := 0
	for i < len(ds) && i < len(ts) && ds[i] == ts[i] {
		i++
	}
	var out []string
	for range ds[i:] {
		out = append(out, "..")
	}
	out = append(out, ts[i:]...)
	if len(out) == 0 {
		return "."
	}
	return strings.Join(out, "/")
}

// docrootNotes describe the docroot of a release target for the target card.
func docrootNotes(ctx context.Context, c remote.Client, t *config.Target) []Note {
	if t.Docroot == "" || !t.IsReleases() {
		return nil
	}
	st, err := deploy.ReadDocroot(ctx, c, t.DocrootPath())
	if err != nil {
		return nil
	}
	want := docrootLink(t, c)
	switch {
	case st.Kind == deploy.DocrootLink && st.Target == want:
		return []Note{muted("docroot " + t.Docroot + " → " + want)}
	case st.Kind == deploy.DocrootLink:
		return []Note{warnNote("docroot " + t.Docroot + " links to " + st.Target + ", not to the live release")}
	case st.Kind == deploy.DocrootDir:
		return []Note{warnNote("docroot " + t.Docroot + " is still a folder; hoist docroot links it to the live release")}
	}
	return []Note{warnNote("docroot " + t.Docroot + " is missing; hoist docroot creates the link")}
}

// rollbackDocroot puts back the folder hoist docroot replaced.
func (a *App) rollbackDocroot(ctx context.Context, p *config.Project, m *deploy.Manifest, o RollbackOptions, saved *SavedPlan) error {
	backups := deploy.Backups{Dir: filepath.Join(p.Root, config.BackupsDir)}
	name := m.Target
	if a.TargetName != "" && a.TargetName != m.Target {
		return Usagef("backup %s belongs to target %q, not %q", m.ID, m.Target, a.TargetName)
	}
	switch {
	case m.Docroot == nil:
		return Usagef("backup %s is damaged: it does not say what hoist docroot changed", m.ID)
	case m.RolledBackBy != "" && !o.Force:
		return Usagef("backup %s was already rolled back by %s (pass --force to apply it again)", m.ID, m.RolledBackBy)
	case o.DryRun:
		return Usagef("a docroot rollback reads the server; use --plan to see it without changing anything")
	}
	s, err := a.session(p, name)
	if err != nil {
		return err
	}
	t := s.Target
	if saved != nil {
		if err := saved.checkTarget(t); err != nil {
			return err
		}
	} else if err := a.confirmable("rollback", t.IsLive(), o.Yes, o.Plan, a.asks()); err != nil {
		return err
	}
	rep := a.newRunReport("rollback", s)
	a.header("rollback", s, "docroot")
	defer a.emit(Idle{})
	c, err := a.connect(ctx, t, o.TrustHost)
	if err != nil {
		return a.fail(rep, Failure(err))
	}
	defer c.Close()
	if !o.Plan {
		release, err := a.lockRun(ctx, s, c, "rollback")
		if err != nil {
			a.emit(Idle{})
			a.targetCard(s, c.status())
			return a.lockedOut(rep, err)
		}
		defer release()
	}
	a.targetCard(s, append(c.status(), docrootNotes(ctx, c, t)...))
	d := *m.Docroot
	d.Revert = true
	op := a.newOp(s, c, deploy.KindRollback)
	op.spec.Docroot, op.spec.RollsBack = &d, m.ID
	if op.prep, err = deploy.PrepareDocroot(ctx, c, op.spec); err != nil {
		var de *deploy.DocrootError
		if errors.As(err, &de) {
			return a.fail(rep, Usagef("%v; hoist changed nothing", err))
		}
		return a.fail(rep, Failure(err))
	}
	plan := Plan{Title: "Rollback", Meta: []string{"undo " + m.ID, t.Docroot}, Flat: true,
		Notes: []Note{textNote("removes the link " + d.Path + " → " + d.Link)}}
	if d.Aside != "" {
		plan.Notes = append(plan.Notes, textNote("moves "+d.Aside+" back to "+d.Path),
			warnNote("the web server serves the old folder again, not the live release"))
	}
	mark := func(id string) {
		m.RolledBackBy = id
		if err := backups.Save(m); err != nil {
			a.emit(Warn{Text: "could not mark backup " + m.ID + " as rolled back: " + err.Error()})
		}
	}
	if saved != nil {
		rep.PlanID = saved.ID
		appr, err := deploy.Authorize(op.prep, deploy.Request{Armed: true, Confirm: deploy.ConfirmPlan, Plan: saved.Gate()})
		var drift *deploy.PlanDriftError
		if errors.As(err, &drift) {
			op.discard()
			return a.planDrifted(rep, saved, drift.Reason)
		}
		if err != nil {
			op.discard()
			return a.fail(rep, Failure(err))
		}
		a.emit(PlanCard{Plan: plan})
		err = a.docrootExecute(ctx, op, appr, rep, mark)
		if op.prep.Executed() {
			a.RT.Plans(p.Root).Remove(saved)
		}
		return err
	}
	a.emit(PlanCard{Plan: plan})
	if o.Plan {
		f := &flow{a: a, command: "rollback", o: op, rep: rep, armed: true}
		sp, err := f.newSavedPlan()
		if err != nil {
			return a.fail(rep, Failure(err))
		}
		return f.store(sp)
	}
	appr, err := a.confirmDocroot(ctx, "rollback", op, t, plan, o.Yes, "Roll back", "Put "+t.Docroot+" back as it was on "+t.Name+"?")
	if err != nil {
		op.discard()
		return a.done(rep, err)
	}
	return a.docrootExecute(ctx, op, appr, rep, mark)
}
