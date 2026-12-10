package app

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/rasalas/hoist/internal/config"
	"github.com/rasalas/hoist/internal/deploy"
	"github.com/rasalas/hoist/internal/gitdiff"
	"github.com/rasalas/hoist/internal/meta"
	"github.com/rasalas/hoist/internal/remote"
)

// RollbackOptions are the flags of hoist rollback.
type RollbackOptions struct {
	Backup    string // empty: the newest that can be rolled back
	List      bool
	DryRun    bool
	Yes       bool
	TrustHost bool
	Force     bool
	ShowDiff  bool
	Plan      bool
	Apply     string
	Changed   []string // flags given besides --apply
}

// Rollback undoes a run from its backup (hoist rollback).
func (a *App) Rollback(ctx context.Context, o RollbackOptions) error {
	p, err := a.LoadProject()
	if err != nil {
		return err
	}
	backups := deploy.Backups{Dir: filepath.Join(p.Root, config.BackupsDir)}
	if o.List {
		return a.listBackups(backups)
	}
	var saved *SavedPlan
	if o.Apply != "" {
		args := 0
		if o.Backup != "" {
			args = 1
		}
		if err := applyConflicts(o.Changed, args); err != nil {
			return err
		}
		if saved, err = a.loadPlan(p.Root, o.Apply, "rollback"); err != nil {
			return err
		}
		o.Backup, o.Force = saved.RollsBack, saved.Options.Force
	}
	if o.Backup != "" && !meta.IsReleaseID(o.Backup) {
		if m, err := backups.Load(o.Backup); err == nil && m.Kind == deploy.KindDocroot {
			return a.rollbackDocroot(ctx, p, m, o, saved)
		} else if err == nil && m.Kind == deploy.KindDocrootRemoval {
			return Usagef("backup %s records that hoist docroot --remove-old deleted the old web folder; that cannot be rolled back", m.ID)
		}
	}
	if t := a.releaseTarget(p, o, saved, backups); t != nil {
		return a.rollbackRelease(ctx, p, t, o, saved)
	}
	var m *deploy.Manifest
	name := a.TargetName
	if o.Backup != "" {
		if m, err = backups.Load(o.Backup); err != nil {
			return Usage(err)
		}
		if name != "" && name != m.Target {
			return Usagef("backup %s belongs to target %q, not %q", m.ID, m.Target, name)
		}
		name = m.Target
	}
	t, err := p.Target(name)
	if err != nil {
		return Usage(err)
	}
	if m == nil {
		if m, err = backups.Latest(t.Name); err != nil {
			return Usage(err)
		}
	}
	switch {
	case m.State == deploy.StateUnchanged || m.State == deploy.StateRestored:
		return Usagef("backup %s: that run left the server unchanged; nothing to roll back", m.ID)
	case m.RolledBackBy != "" && !o.Force:
		return Usagef("backup %s was already rolled back by %s (pass --force to apply it again)", m.ID, m.RolledBackBy)
	case m.RemoteRoot != t.RemoteRoot && m.Kind != deploy.KindMkdir:
		return Usagef("backup %s was taken from %s, but target %s now points at %s", m.ID, m.RemoteRoot, t.Name, t.RemoteRoot)
	}
	a.warnings(p)
	strategy, err := RollbackStrategy(m)
	if err != nil {
		return Usage(err)
	}
	s := &Session{Project: p, Target: t, Strategy: strategy}
	rp, err := strategy.PlanRollback(m, backups.Path(m.ID))
	if err != nil {
		return Failure(err)
	}
	if saved != nil {
		if err := saved.checkTarget(t); err != nil {
			return err
		}
	}
	if o.DryRun {
		a.header("rollback", s, "dry run")
		a.targetCard(s, []Note{muted("backup "+m.ID, m.Kind+", "+string(m.State))})
		plan := Plan{Title: "Rollback", Meta: []string{"undo " + m.ID}, Summary: true}
		for _, it := range rp.Uploads {
			plan.Files = append(plan.Files, File{Path: it.Rel, Change: Modified, Size: it.Size})
		}
		for _, it := range rp.Deletes {
			plan.Deletes = append(plan.Deletes, File{Path: it.Rel, Change: Removed})
		}
		a.emit(PlanCard{Plan: plan})
		a.emit(Remark{Text: "Dry run: nothing was changed."})
		return nil
	}
	if saved == nil {
		if err := a.confirmable("rollback", t.IsLive(), o.Yes, o.Plan, a.asks()); err != nil {
			return err
		}
	}
	return a.rollbackRun(ctx, s, o, m, rp, saved)
}

func (a *App) listBackups(b deploy.Backups) error {
	all, err := b.List(a.TargetName)
	if err != nil {
		return Failure(err)
	}
	a.emit(Report{Doc: &BackupList{Dir: b.Dir, Backups: all}})
	return nil
}

// rollbackOp connects the rollback plan to the server and checks it.
func (a *App) rollbackOp(ctx context.Context, s *Session, c remote.Client, force bool, m *deploy.Manifest, rp deploy.RollbackPlan) (*op, *meta.Marker, error) {
	current, raw, err := meta.Store{C: c, Root: s.Target.RemoteRoot}.ReadMarker(ctx)
	if err != nil {
		return nil, nil, Failure(err)
	}
	if !force && m.Kind != deploy.KindMkdir {
		if err := a.markerMatches(m, current, raw); err != nil {
			return nil, current, err
		}
	}
	o := a.newOp(s, c, deploy.KindRollback)
	o.spec.Uploads, o.spec.Deletes = rp.Uploads, rp.Deletes
	o.spec.Base = func(it deploy.Item) (deploy.Expect, error) { return rp.Expect[it.Remote], nil }
	o.baseLabel = "as pushed"
	o.spec.RollsBack, o.spec.PrevMarker = m.ID, raw
	branch := ""
	if pm, err := meta.ParseMarker(rp.Marker); err == nil {
		o.spec.Commit, branch = pm.Commit, pm.Branch
	}
	if o.spec.Hooks, err = a.fileHooks(s, c, o, "", config.HookAfterRollback, o.spec.Commit, branch); err != nil {
		return nil, current, err
	}
	o.spec.RemoveDirs, o.spec.Mkdirs = rp.RemoveDirs, rp.Mkdirs
	if rp.Marker != nil || rp.RemoveMarker {
		o.spec.Marker = func(deploy.MarkerInput) ([]byte, bool) { return rp.Marker, rp.RemoveMarker }
	}
	if err := o.inspect(ctx, a.checkProgress); err != nil {
		return nil, current, Failure(err)
	}
	return o, current, nil
}

// markerMatches refuses to roll back a push that a later deploy built on.
func (a *App) markerMatches(m *deploy.Manifest, current *meta.Marker, raw []byte) error {
	expected := m.PreviousMarker
	if m.WroteMarker {
		expected = m.WrittenMarker
	}
	if sameJSON(raw, expected) {
		return nil
	}
	what := "no deploy marker"
	if current != nil {
		what = fmt.Sprintf("commit %s, %s, backup %q", gitdiff.Short(current.Commit), MarkerSummary(current), current.Backup)
	}
	a.emit(Idle{})
	a.emit(Fail{Text: fmt.Sprintf("the server's deploy marker does not belong to backup %s (it shows %s).", m.ID, what),
		Lines: []string{"Someone deployed after it, so rolling it back would mix versions. Roll back the later deploy first, or pass --force."}})
	return Silent(ExitDrift)
}

// sameJSON compares ignoring layout: the manifest stores the marker re-indented.
func sameJSON(a, b []byte) bool {
	var ca, cb bytes.Buffer
	if json.Compact(&ca, a) != nil || json.Compact(&cb, b) != nil {
		return bytes.Equal(bytes.TrimSpace(a), bytes.TrimSpace(b))
	}
	return bytes.Equal(ca.Bytes(), cb.Bytes())
}

func (a *App) rollbackRun(ctx context.Context, s *Session, ro RollbackOptions, m *deploy.Manifest, rp deploy.RollbackPlan, saved *SavedPlan) error {
	t := s.Target
	rep := a.newRunReport("rollback", s)
	rep.Uploads, rep.Deletes = rp.Uploads, rp.Deletes
	rep.RollsBack = m.ID
	a.header("rollback", s)
	defer a.emit(Idle{})
	c, err := a.connect(ctx, t, ro.TrustHost)
	if err != nil {
		return a.fail(rep, Failure(err))
	}
	defer c.Close()
	// Undoing new folders only removes empty ones; the lock's own .hoist/
	// would keep a removed remote root from being empty.
	if !ro.Plan && m.Kind != deploy.KindMkdir {
		release, err := a.lockRun(ctx, s, c, "rollback")
		if err != nil {
			a.emit(Idle{})
			a.targetCard(s, c.status())
			return a.lockedOut(rep, err)
		}
		defer release()
	}
	a.emit(Busy{Text: "Reading the deploy marker"})
	o, current, err := a.rollbackOp(ctx, s, c, ro.Force, m, rp)
	a.emit(Idle{})
	rep.MarkerChecked, rep.Marker = true, current
	a.targetCard(s, append(c.status(), markerNotes(current, true)...))
	if err != nil {
		var ee *ExitError
		if errors.As(err, &ee) && ee.Code == ExitDrift {
			rep.Result = "drift"
		}
		return a.done(rep, err)
	}
	defer o.discard()
	rep.Backup = o.backupID()
	for _, it := range o.identical() {
		rep.Identical = append(rep.Identical, it.Rel)
	}
	f := &flow{a: a, command: "rollback", o: o, rep: rep, verb: "Roll back", prep: "on", armed: true, force: ro.Force,
		yes: ro.Yes && !t.IsLive(), showDiff: ro.ShowDiff,
		plan: Plan{Title: "Rollback", Meta: []string{"undo " + m.ID}}}
	if n := len(o.identical()); n > 0 {
		f.plan.Notes = append(f.plan.Notes, muted(fmt.Sprintf("%d %s already restored on the server", n, plural(n, "file is", "files are"))))
	}
	dirs := removableDirs(ctx, c, o.spec.RemoveDirs)
	for _, d := range o.spec.RemoveDirs {
		if dirs[d] {
			f.plan.Notes = append(f.plan.Notes, muted("removes the folder "+d+" (created by "+m.ID+")"))
			if root := absRoot(c, t.RemoteRoot); root == d || strings.HasPrefix(root, strings.TrimSuffix(d, "/")+"/") {
				f.plan.Notes = append(f.plan.Notes, warnNote("remote_root of "+t.Name+" is "+t.RemoteRoot+"; change it after removing "+d))
			}
		} else if m.Kind == deploy.KindMkdir {
			f.plan.Notes = append(f.plan.Notes, muted("keeps the folder "+d+": it is no longer empty"))
		}
	}
	recreate := 0
	for _, d := range o.prep.NewDirs() {
		if slices.Contains(rp.Mkdirs, d) {
			recreate++
			f.plan.Notes = append(f.plan.Notes, muted("recreates the folder "+o.relDir(d)+"/ (removed by "+m.ID+")"))
		}
	}
	// run confirms (or saves the plan) and executes; with mark it records
	// the rollback on m (folder removals are not recorded).
	run := func(mark bool) error {
		if ro.Plan {
			return f.savePlan(nil)
		}
		appr, err := f.confirm(ctx)
		if err != nil {
			return a.done(rep, err)
		}
		err = f.execute(ctx, appr)
		if mark && o.prep.Kept() {
			a.markRolledBack(o, m)
		}
		return err
	}
	if saved != nil {
		err := saved.apply(ctx, f)
		if o.prep.Kept() {
			a.markRolledBack(o, m)
		}
		return err
	}
	switch {
	case m.Kind == deploy.KindMkdir && len(dirs) > 0:
		f.extra = len(dirs)
		f.done = fmt.Sprintf("%d empty %s removed", len(dirs), plural(len(dirs), "folder"))
		f.ask = func(int, int, int64) string {
			return fmt.Sprintf("Remove %d empty %s on %s?", len(dirs), plural(len(dirs), "folder"), t.Name)
		}
		return run(false)
	case len(o.uploads())+len(o.deletes()) == 0 && (m.Kind == deploy.KindMark || m.Kind == deploy.KindDeploy && m.WroteMarker && rp.Marker != nil):
		// hoist mark, or a push that only changed the marker's overlay (ADR 036).
		f.extra, f.done = 1, "deploy marker restored"
		f.plan.Notes = append(f.plan.Notes, muted(markerChange(current, rp.Marker)))
		f.ask = func(int, int, int64) string { return "Restore the previous deploy marker on " + t.Name + "?" }
		return run(true)
	case len(o.uploads())+len(o.deletes()) == 0 && recreate > 0:
		f.extra = recreate
		f.done = fmt.Sprintf("%d %s recreated", recreate, plural(recreate, "folder"))
		f.ask = func(int, int, int64) string {
			return fmt.Sprintf("Recreate %d %s on %s?", recreate, plural(recreate, "folder"), t.Name)
		}
		return run(true)
	case len(o.uploads())+len(o.deletes()) == 0:
		f.plan.Empty = "Nothing to roll back: the server already matches the state before " + m.ID + "."
		f.printPlan()
		rep.Result = "nothing"
		return a.done(rep, nil)
	}
	return run(true)
}

// markRolledBack records a completed rollback on the original backup.
func (a *App) markRolledBack(o *op, m *deploy.Manifest) {
	cur, err := o.spec.Backups.Load(o.backupID())
	if err != nil || cur.State != deploy.StateDeployed {
		return
	}
	m.RolledBackBy = o.backupID()
	if err := o.spec.Backups.Save(m); err != nil {
		a.emit(Warn{Text: "could not mark " + m.ID + " as rolled back: " + err.Error(), Now: true})
	}
}

// removableDirs reports which of the folders exist and are empty.
func removableDirs(ctx context.Context, c remote.Client, dirs []string) map[string]bool {
	out := map[string]bool{}
	for _, d := range dirs {
		if es, err := c.List(ctx, d); err == nil && len(es) == 0 {
			out[d] = true
		}
	}
	return out
}

// absRoot resolves a remote root relative to the login folder.
func absRoot(c remote.Client, root string) string {
	if !strings.HasPrefix(root, "/") {
		root = path.Join(remote.Home(c), root)
	}
	return path.Clean(root)
}

// releaseTarget is the release target a rollback switches, or nil when it
// undoes a backup the usual way.
func (a *App) releaseTarget(p *config.Project, o RollbackOptions, saved *SavedPlan, backups deploy.Backups) *config.Target {
	name := a.TargetName
	if name == "" && saved != nil {
		name = saved.Target.Name
	}
	if o.Backup != "" && !meta.IsReleaseID(o.Backup) {
		m, err := backups.Load(o.Backup)
		if err != nil || m.Strategy != deploy.ReleasesName {
			return nil
		}
		if name == "" {
			name = m.Target
		}
	}
	t, err := p.Target(name)
	if err != nil || !t.IsReleases() {
		return nil
	}
	return t
}
