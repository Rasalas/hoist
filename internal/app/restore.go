package app

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"strings"

	"github.com/rasalas/hoist/internal/deploy"
	"github.com/rasalas/hoist/internal/gitdiff"
	"github.com/rasalas/hoist/internal/meta"
	"github.com/rasalas/hoist/internal/remote"
	"github.com/rasalas/hoist/internal/snapshot"
)

// RestoreOptions are the flags of hoist restore.
type RestoreOptions struct {
	Args      []string // [snapshot-id] [paths...]
	From      string
	Excludes  []string
	Delete    bool
	Fast      bool
	DryRun    bool
	Yes       bool
	TrustHost bool
	Plan      bool
	Apply     string
	Changed   []string // flags given besides --apply (and --from)
}

// restoreRun compares one snapshot with the server and puts it back.
type restoreRun struct {
	a     *App
	sess  *Session
	opts  RestoreOptions
	args  []string // path arguments, saved with --plan
	m     *snapshot.Manifest
	dir   string // folder with files/
	paths []string

	o       *op
	current *meta.Marker
}

func inScope(rel string, paths []string) bool {
	if len(paths) == 0 {
		return true
	}
	for _, p := range paths {
		if rel == p || strings.HasPrefix(rel, p+"/") {
			return true
		}
	}
	return false
}

// Restore puts the server back to a snapshot (hoist restore).
func (a *App) Restore(ctx context.Context, o RestoreOptions) error {
	p, err := a.LoadProject()
	if err != nil {
		return err
	}
	args := o.Args
	var saved *SavedPlan
	if o.Apply != "" {
		if err := applyConflicts(o.Changed, len(args)); err != nil {
			return err
		}
		if saved, err = a.loadPlan(p.Root, o.Apply, "restore"); err != nil {
			return err
		}
		args = append([]string{saved.Snapshot}, saved.Options.Paths...)
		o.Excludes, o.Delete, o.Fast = saved.Options.Excludes, saved.Armed, saved.Options.Fast
	}
	store := a.snapshotStore(p, o.From)
	var m *snapshot.Manifest
	if len(args) > 0 {
		if mm, err := store.Load(args[0]); err == nil {
			m, args = mm, args[1:]
		}
	}
	name := a.TargetName
	if m != nil {
		if name != "" && name != m.Target {
			return Usagef("snapshot %s belongs to target %q, not %q", m.ID, m.Target, name)
		}
		name = m.Target
	}
	t, err := p.Target(name)
	if err != nil {
		return Usage(err)
	}
	if m == nil {
		if m, err = store.Latest(t.Name, t.RemoteRoot, true); err != nil {
			return Failure(err)
		}
		if m == nil {
			return Usagef("no complete snapshot of %q in %s; take one with hoist backup (or name an incomplete one)", t.Name, store.Dir)
		}
	}
	if m.RemoteRoot != t.RemoteRoot {
		return Usagef("snapshot %s was taken from %s, but target %s now points at %s", m.ID, m.RemoteRoot, t.Name, t.RemoteRoot)
	}
	paths, err := remoteRels(t.RemoteRoot, args)
	if err != nil {
		return Usage(err)
	}
	for _, rp := range paths {
		if t.IsReleases() && !inScope(rp, []string{meta.SharedDir}) {
			return Usagef("%s is not below shared/: hoist restore puts back shared/ on a release target; hoist rollback switches the code back", rp)
		}
		if !inScope(rp, m.Paths) {
			return Usagef("%s is not part of snapshot %s (it covers %s)", rp, m.ID, strings.Join(m.Paths, ", "))
		}
	}
	if !m.Complete {
		if o.Delete {
			return Usagef("snapshot %s is incomplete; --delete would remove files it failed to copy", m.ID)
		}
		a.emit(Warn{Text: fmt.Sprintf("snapshot %s is incomplete: files that failed to copy are not restored", m.ID), Now: true})
	}
	if saved != nil {
		if err := saved.checkTarget(t); err != nil {
			return err
		}
	}
	a.warnings(p)
	strategy, err := StrategyFor(t)
	if err != nil {
		return Usage(err)
	}
	if t.IsReleases() && len(paths) == 0 {
		if !inScope(meta.SharedDir, m.Paths) {
			return Usagef("snapshot %s holds no shared/ (it covers %s); code goes back with hoist rollback", m.ID, strings.Join(m.Paths, ", "))
		}
		paths = []string{meta.SharedDir}
	}
	r := &restoreRun{a: a, sess: fileSession(&Session{Project: p, Target: t, Strategy: strategy}), opts: o, args: args, m: m, dir: store.Path(m.ID), paths: paths}
	if m.Archive {
		if r.dir, err = store.Extract(m.ID); err != nil {
			return Failure(err)
		}
		defer os.RemoveAll(r.dir)
	}
	if saved == nil && !o.DryRun {
		if err := a.confirmable("restore", t.IsLive(), o.Yes, o.Plan, a.asks()); err != nil {
			return err
		}
	}
	return r.run(ctx, saved)
}

// prepare compares the snapshot with the server; unless dry, it also backs
// up the server files the restore would change.
func (r *restoreRun) prepare(ctx context.Context, c remote.Client, dry bool) error {
	t := r.sess.Target
	skip := excluder(append(append([]string{}, r.m.Excludes...), r.opts.Excludes...))
	var wants []deploy.Want
	locals := map[string]string{}
	for _, f := range r.m.Files {
		if !inScope(f.Path, r.paths) || skip(f.Path, false) {
			continue
		}
		local := f.Local(r.dir)
		locals[f.Path] = local
		wants = append(wants, deploy.Want{Rel: f.Path, Remote: remote.Join(t.RemoteRoot, f.Path), Size: f.Size,
			Content: func() ([]byte, error) { return os.ReadFile(local) }})
	}
	// Exact: a restore brings back the snapshot's bytes, line endings included.
	checks, err := deploy.Verify(ctx, c, wants, deploy.VerifyOptions{Fast: r.opts.Fast, Exact: true, Jobs: DefaultJobs, Dial: r.a.moreConns(c),
		Warn:     func(m string) { r.a.emit(Info{Text: m, Now: true}) },
		Progress: func(done, total int) { r.a.emit(Busy{Text: "Comparing with the server", Done: done, Total: total}) },
		Between:  r.a.held.touch})
	if err != nil {
		return err
	}
	run := r.a.newOp(r.sess, c, deploy.KindRestore)
	for _, ch := range checks {
		kind := gitdiff.Modified
		switch ch.Status {
		case deploy.VerifyOK:
			continue
		case deploy.VerifyMissing:
			kind = gitdiff.Added
		}
		run.spec.Uploads = append(run.spec.Uploads, deploy.Item{Op: deploy.Upload, Kind: kind, Rel: ch.Rel, Local: locals[ch.Rel], Remote: ch.Remote, Size: ch.LocalSize})
	}
	if r.opts.Delete {
		scope := r.paths
		if len(scope) == 0 {
			scope = r.m.Paths
		}
		r.a.emit(Busy{Text: "Listing server files", Ellipsis: true})
		files, _, errs := snapshot.Scan(ctx, c, t.RemoteRoot, scope, skip, nil)
		for _, e := range errs {
			if !errors.Is(e, fs.ErrNotExist) {
				return e
			}
		}
		for _, e := range files {
			if _, ok := r.m.File(e.Rel); !ok {
				run.spec.Deletes = append(run.spec.Deletes, deploy.Item{Op: deploy.Delete, Kind: gitdiff.Deleted, Rel: e.Rel, Remote: e.Path})
			}
		}
	}
	cur, raw, err := meta.Store{C: c, Root: t.MetaRoot()}.ReadMarker(ctx)
	if err != nil && raw == nil {
		return err
	}
	r.current, run.spec.PrevMarker, run.spec.Snapshot = cur, raw, r.m.ID
	if mk, err := meta.ParseMarker(r.m.Marker); err == nil {
		run.spec.Commit = mk.Commit
	}
	run.spec.Marker = r.marker
	r.o = run
	if dry || len(run.spec.Uploads)+len(run.spec.Deletes) == 0 {
		return nil
	}
	return run.inspect(ctx, r.a.checkProgress)
}

// releaseFiles counts the snapshot's files outside shared/ on a release target.
func (r *restoreRun) releaseFiles() int {
	if !r.sess.Target.IsReleases() {
		return 0
	}
	n := 0
	for _, f := range r.m.Files {
		if !inScope(f.Path, []string{meta.SharedDir}) {
			n++
		}
	}
	return n
}

func (r *restoreRun) hasMarker() bool {
	return len(r.m.Marker) > 0 && string(r.m.Marker) != "null"
}

// marker decides what a run does to the deploy marker: only a full
// restore puts back the snapshot's marker (or removes the current one).
func (r *restoreRun) marker(in deploy.MarkerInput) ([]byte, bool) {
	if r.sess.Target.IsReleases() {
		return nil, false // the marker names the live release, which a restore does not touch
	}
	prev := r.o.spec.PrevMarker
	full := len(r.paths) == 0 && r.m.Full() && len(r.opts.Excludes) == 0 && len(in.Uploads) == len(in.Planned)
	if !full || sameJSON(prev, r.m.Marker) {
		return nil, false
	}
	if !r.hasMarker() {
		return nil, prev != nil
	}
	// The manifest re-indents the marker; write it in deployed.json's own layout.
	var c, mk bytes.Buffer
	if json.Compact(&c, r.m.Marker) != nil || json.Indent(&mk, c.Bytes(), "", "  ") != nil {
		mk.Reset()
		mk.Write(r.m.Marker)
	}
	mk.WriteByte('\n')
	return mk.Bytes(), false
}

func (r *restoreRun) markerNote() string {
	if r.sess.Target.IsReleases() {
		return "restores shared/ only; the deploy marker and the live release stay as they are"
	}
	if len(r.paths) > 0 || !r.m.Full() || len(r.opts.Excludes) > 0 {
		return "partial restore: the deploy marker stays as it is"
	}
	if sameJSON(r.o.spec.PrevMarker, r.m.Marker) {
		return ""
	}
	if r.hasMarker() {
		if mk, err := meta.ParseMarker(r.m.Marker); err == nil {
			return "the deploy marker goes back to commit " + gitdiff.Short(mk.Commit) + " (as in the snapshot)"
		}
		return "the deploy marker goes back to the snapshot's"
	}
	return "the snapshot had no deploy marker, so the current one is removed"
}

func (r *restoreRun) run(ctx context.Context, saved *SavedPlan) error {
	a := r.a
	t := r.sess.Target
	rep := a.newRunReport("restore", r.sess)
	rep.Snapshot = r.m.ID
	dry := r.opts.DryRun
	if dry {
		a.header("restore", r.sess, "dry run")
	} else {
		a.header("restore", r.sess)
	}
	defer a.emit(Idle{})
	c, err := a.connect(ctx, t, r.opts.TrustHost)
	if err != nil {
		return a.fail(rep, Failure(err))
	}
	defer c.Close()
	if !dry && !r.opts.Plan {
		release, err := a.lockRun(ctx, r.sess, c, "restore")
		if err != nil {
			a.emit(Idle{})
			a.targetCard(r.sess, c.status())
			return a.lockedOut(rep, err)
		}
		defer release()
	}
	err = r.prepare(ctx, c, dry)
	a.emit(Idle{})
	status := c.status()
	if err == nil {
		status = append(status, markerNotes(r.current, true)...)
	}
	a.targetCard(r.sess, status)
	if err != nil {
		if r.o != nil {
			r.o.discard()
		}
		return a.fail(rep, Failure(err))
	}
	o := r.o
	defer o.discard()
	rep.Uploads, rep.Deletes = o.uploads(), o.deletes()
	rep.MarkerChecked, rep.Marker, rep.Backup = true, r.current, o.backupID()
	for _, it := range o.identical() {
		rep.Identical = append(rep.Identical, it.Rel)
	}
	// Deletes exist only with --delete, which arms them (ADR 017).
	f := &flow{a: a, command: "restore", o: o, rep: rep, verb: "Restore", prep: "on", armed: r.opts.Delete, yes: r.opts.Yes && !t.IsLive(),
		plan: Plan{Title: "Restore", Meta: []string{"snapshot " + r.m.ID}}}
	if n := r.markerNote(); n != "" {
		f.plan.Notes = append(f.plan.Notes, muted(n))
	}
	if !r.m.Complete {
		f.plan.Notes = append(f.plan.Notes, warnNote("snapshot "+r.m.ID+" is incomplete: files that failed to copy are not restored"))
	}
	if n := r.releaseFiles(); n > 0 {
		f.plan.Notes = append(f.plan.Notes, muted(fmt.Sprintf("%d %s of release %s in the snapshot %s not restored; hoist rollback %s switches the code back",
			n, plural(n, "file"), r.m.Release, plural(n, "is", "are"), r.m.Release)))
	}
	if saved != nil {
		return saved.apply(ctx, f)
	}
	if len(o.uploads())+len(o.deletes()) == 0 {
		f.plan.Empty = "Nothing to restore: the server already matches snapshot " + r.m.ID + "."
		f.printPlan()
		rep.Result = "nothing"
		return a.done(rep, nil)
	}
	if dry {
		f.prepare()
		f.printPlan()
		a.emit(Remark{Text: "Dry run: nothing was changed."})
		rep.Result = "dry-run"
		return a.done(rep, nil)
	}
	if r.opts.Plan {
		f.planOpts = &PlanOptions{Paths: r.args, Excludes: r.opts.Excludes, Fast: r.opts.Fast}
		return f.savePlan(nil)
	}
	appr, err := f.confirm(ctx)
	if err != nil {
		return a.done(rep, err)
	}
	return f.execute(ctx, appr)
}
