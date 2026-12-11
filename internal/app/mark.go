package app

import (
	"context"
	"fmt"
	"time"

	"github.com/rasalas/hoist/internal/deploy"
	"github.com/rasalas/hoist/internal/gitdiff"
	"github.com/rasalas/hoist/internal/meta"
)

// MarkOptions are the flags of hoist mark.
type MarkOptions struct {
	Commit    string // empty: HEAD
	Yes       bool
	Force     bool
	TrustHost bool
	Plan      bool
	Apply     string
	Changed   []string // flags given besides --apply
}

// Mark records a commit as deployed once the server matches it (hoist mark).
func (a *App) Mark(ctx context.Context, o MarkOptions) error {
	pl, err := a.newPlanned(Range{}, nil)
	if err != nil {
		return err
	}
	s, t := pl.sess, pl.sess.Target
	if pl.repo == nil {
		return Usagef("hoist mark needs a git repository")
	}
	var saved *SavedPlan
	args := 0
	if o.Commit != "" {
		args = 1
	}
	if o.Apply != "" {
		if err := applyConflicts(o.Changed, args); err != nil {
			return err
		}
		if saved, err = a.loadPlan(s.Project.Root, o.Apply, "mark"); err != nil {
			return err
		}
		if err := saved.checkTarget(t); err != nil {
			return err
		}
		o.Commit, o.Force = saved.Commit, saved.Options.Force
	}
	ref := "HEAD"
	if o.Commit != "" {
		ref = o.Commit
	}
	rg, err := pl.repo.ResolveExact(ref, ref)
	if saved != nil {
		ref = gitdiff.Short(saved.Commit)
	}
	if err != nil {
		return Usage(err)
	}
	commit := rg.Base
	if saved == nil {
		if err := a.confirmable("mark", t.IsLive(), o.Yes, o.Plan, a.asks()); err != nil {
			return err
		}
	}

	rep := a.newRunReport("mark", s)
	rep.Commit = commit
	a.header("mark", s)
	defer a.emit(Idle{})
	c, err := a.connect(ctx, t, o.TrustHost)
	if err != nil {
		return a.fail(rep, Failure(err))
	}
	defer c.Close()
	if !o.Plan {
		release, err := a.lockRun(ctx, s, c, "mark")
		if err != nil {
			a.emit(Idle{})
			a.targetCard(s, c.status())
			return a.lockedOut(rep, err)
		}
		defer release()
	}
	a.emit(Busy{Text: "Reading the deploy marker"})
	current, raw, err := meta.Store{C: c, Root: t.MetaRoot()}.ReadMarker(ctx)
	a.emit(Idle{})
	rep.MarkerChecked, rep.Marker = err == nil, current
	a.targetCard(s, append(c.status(), markerNotes(current, err == nil)...))
	if err != nil {
		return a.fail(rep, Failure(err))
	}

	if t.IsReleases() {
		// The marker of a release target names the live release.
		a.emit(Busy{Text: "Reading the live release"})
		live, err := needLive(ctx, c, t, "mark")
		a.emit(Idle{})
		if err != nil {
			return a.fail(rep, err)
		}
		pl.live = live
	}
	vr := &VerifyReport{Target: t, Ref: ref, Commit: commit, Scope: "all"}
	if err := a.compare(ctx, c, pl, VerifyOptions{}, vr, "mark"); err != nil {
		return a.fail(rep, err)
	}
	rep.Verify = vr
	matched := len(vr.Problems) == 0
	if !matched && !o.Force {
		rep.Result = "mismatch"
		a.emit(verifyMessage(pl, vr, muted("nothing was written; hoist mark --force writes the marker anyway")))
		return a.done(rep, Silent(ExitDrift))
	}
	if matched {
		a.emit(verifyMessage(pl, vr))
	} else {
		a.emit(Message{Kind: MessageWarn, Title: []string{fmt.Sprintf("--force: %d of %d files do not match %s", len(vr.Problems), vr.Checked, gitdiff.Short(commit))},
			Notes: []Note{muted("the marker will say \"mark\": \"forced\"; hoist verify lists the differences")}})
	}
	release := ""
	if pl.live != nil {
		release = pl.live.Current
	}
	if current != nil && current.Commit == commit && current.Release == release && matched && saved == nil {
		a.emit(Message{Kind: MessageOK, Title: []string{"Nothing to do: the deploy marker already names " + gitdiff.Short(commit)}})
		rep.Result = "nothing"
		return a.done(rep, nil)
	}

	run := a.newOp(fileSession(s), c, deploy.KindMark)
	run.spec.Commit, run.spec.PrevMarker = commit, raw
	mark := "verified"
	if !matched {
		mark = "forced"
	}
	branch := ""
	if head, err := pl.repo.ResolveExact("HEAD", "HEAD"); err == nil && head.Head == commit {
		branch = pl.repo.Branch(a.RT.Getenv)
	}
	newMarker := func(backupID string) []byte {
		m := &meta.Marker{Schema: meta.MarkerSchema, Commit: commit, Branch: branch, DeployedAt: a.RT.now().UTC().Truncate(time.Second),
			User: a.localUser(), HoistVersion: a.RT.Version, Target: t.Name, Backup: backupID, Mark: mark, Release: release}
		return m.Encode()
	}
	run.spec.Marker = func(in deploy.MarkerInput) ([]byte, bool) { return newMarker(in.BackupID), false }
	if err := run.inspect(ctx, nil); err != nil {
		return a.fail(rep, Failure(err))
	}
	defer run.discard()
	rep.Backup = run.backupID()
	f := &flow{a: a, command: "mark", o: run, rep: rep, verb: "Mark", force: o.Force, yes: o.Yes && !t.IsLive(),
		extra: 1, done: "deploy marker written",
		plan: Plan{Title: "Mark", Meta: []string{pl.repo.Describe(commit)},
			Notes: []Note{muted(markerChange(current, newMarker("")))}},
		ask: func(int, int, int64) string {
			return "Record " + gitdiff.Short(commit) + " as deployed on " + t.Name + "?"
		}}
	if release != "" {
		f.plan.Meta = append(f.plan.Meta, "release "+release)
	}
	switch {
	case saved != nil:
		return saved.apply(ctx, f)
	case o.Plan:
		return f.savePlan(nil)
	}
	appr, err := f.confirm(ctx)
	if err != nil {
		return a.done(rep, err)
	}
	return f.execute(ctx, appr)
}

// markerChange says what a new marker replaces.
func markerChange(current *meta.Marker, next []byte) string {
	to := "no marker"
	if m, err := meta.ParseMarker(next); err == nil && m != nil {
		to = "commit " + gitdiff.Short(m.Commit)
	}
	if current == nil {
		return "writes the deploy marker: " + to
	}
	return "the deploy marker goes from commit " + gitdiff.Short(current.Commit) + " to " + to
}
