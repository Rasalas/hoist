package app

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"strings"

	"github.com/rasalas/hoist/internal/deploy"
	"github.com/rasalas/hoist/internal/remote"
)

// CleanOptions are the flags of hoist clean.
type CleanOptions struct {
	Dir       string // remote-dir argument
	Yes       bool
	DryRun    bool
	TrustHost bool
	Plan      bool
	Apply     string
	Changed   []string // flags given besides --apply
}

// Clean removes temp files that interrupted runs left on the server (hoist clean).
func (a *App) Clean(ctx context.Context, o CleanOptions) error {
	if err := a.notOnReleases("clean"); err != nil {
		return err
	}
	p, err := a.LoadProject()
	if err != nil {
		return err
	}
	var saved *SavedPlan
	name := a.TargetName
	if o.Apply != "" {
		args := 0
		if o.Dir != "" {
			args = 1
		}
		if err := applyConflicts(o.Changed, args); err != nil {
			return err
		}
		if saved, err = a.loadPlan(p.Root, o.Apply, "clean"); err != nil {
			return err
		}
		o.Dir = ""
		if len(saved.Options.Paths) == 1 {
			o.Dir = saved.Options.Paths[0]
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
	if saved != nil {
		if err := saved.checkTarget(t); err != nil {
			return err
		}
	}
	m, err := deploy.NewMapper(s.Project.Root, t)
	if err != nil {
		return Usage(err)
	}
	dir := t.RemoteRoot
	named := ""
	if o.Dir != "" {
		named = strings.Trim(filepath.ToSlash(o.Dir), "/")
		if named == ".." || strings.HasPrefix(named, "../") || strings.Contains(named, "/../") {
			return Usagef("%s is outside the remote root", o.Dir)
		}
		dir = remote.Join(t.RemoteRoot, named)
	}
	skip := func(rel string, isDir bool) bool {
		if named != "" && (rel == named || strings.HasPrefix(rel, named+"/")) {
			return false
		}
		return isDir && m.SkipsDir(filepath.Join(m.LocalDir, filepath.FromSlash(rel)))
	}
	yes := o.Yes && !t.IsLive()

	a.header("clean", s)
	defer a.emit(Idle{})
	c, err := a.connect(ctx, t, o.TrustHost)
	if err != nil {
		return Failure(err)
	}
	defer c.Close()
	if !o.Plan && !o.DryRun {
		release, err := a.lockRun(ctx, s, c, "clean")
		if err != nil {
			a.emit(Idle{})
			a.targetCard(s, c.status())
			return a.lockedOut(nil, err)
		}
		defer release()
	}
	a.emit(Busy{Text: "Looking for leftover temp files"})
	run := a.newOp(s, c, "")
	run.prep, err = deploy.PrepareLeftovers(ctx, c, run.spec, dir, skip)
	a.emit(Idle{})
	a.targetCard(s, c.status())
	if errors.Is(err, fs.ErrNotExist) {
		return Usagef("%s does not exist on the server", dir)
	}
	if err != nil {
		return Failure(err)
	}
	found := run.prep.LeftoverEntries()
	plan := Plan{Title: "Leftovers", Meta: []string{"below " + dir}, Flat: true,
		Empty: "No leftover temp files below " + dir + "."}
	for _, e := range found {
		plan.Deletes = append(plan.Deletes, File{Path: strings.TrimPrefix(strings.TrimPrefix(e.Path, t.RemoteRoot), "/"), Change: Removed, Size: e.Size})
	}
	if len(found) > 0 {
		plan.Meta = append(plan.Meta, fmt.Sprintf("%d %s", len(found), plural(len(found), "file")))
	}
	req := deploy.Request{Armed: true, Clean: true}
	if saved != nil {
		req.Confirm, req.Plan = deploy.ConfirmPlan, saved.Gate()
		appr, err := deploy.Authorize(run.prep, req)
		var drift *deploy.PlanDriftError
		if errors.As(err, &drift) {
			return a.planDrifted(a.newRunReport("clean", s), saved, drift.Reason)
		}
		if err != nil {
			return Failure(err)
		}
		a.emit(PlanCard{Plan: plan})
		err = a.cleanRun(ctx, appr, len(found))
		if run.prep.Executed() {
			a.RT.Plans(s.Project.Root).Remove(saved)
		}
		return err
	}
	a.emit(PlanCard{Plan: plan})
	if len(found) == 0 {
		return nil
	}
	if o.DryRun {
		a.emit(Line{Text: "Dry run: nothing was removed."})
		return nil
	}
	if o.Plan {
		f := &flow{a: a, command: "clean", o: run, rep: a.newRunReport("clean", s), armed: true}
		sp, err := f.newSavedPlan()
		if err != nil {
			return Failure(err)
		}
		if named != "" {
			sp.Options.Paths = []string{named}
		}
		return f.store(sp)
	}
	review := Review{Verb: "Remove", Target: t.Name, Env: EnvLabel(t), Plan: plan, Armed: true,
		Ask: func(_, d int, _ int64) string {
			return fmt.Sprintf("Remove %d leftover %s on %s?", d, plural(d, "file"), t.Name)
		},
		Diff: func(bool, int) string { return "" }}
	pick := func(sel Selection) deploy.Request {
		r := req
		r.Leftovers = []string{}
		for i, on := range sel.Deletes {
			if on {
				r.Leftovers = append(r.Leftovers, found[i].Path)
			}
		}
		return r
	}
	appr, err := Confirm(ctx, run.prep, req, yes, a.Ask, review, pick, noReport{}, "Remove them?")
	switch {
	case errors.Is(err, ErrDeclined):
		return Silent(ExitAbort)
	case errors.Is(err, deploy.ErrUnconfirmed) || errors.Is(err, deploy.ErrYesOnLive):
		return a.refuseUnconfirmed("clean", t.IsLive(), yes)
	case err != nil:
		return Failure(err)
	}
	return a.cleanRun(ctx, appr, len(appr.Leftovers()))
}

// cleanRun removes the approved leftovers and reports the result.
func (a *App) cleanRun(ctx context.Context, appr deploy.Approval, n int) error {
	out := deploy.Execute(ctx, appr, nil)
	if out.Err != nil {
		return Failure(out.Err)
	}
	var bad []Note
	for _, w := range out.Warnings {
		bad = append(bad, badNote(w))
	}
	if len(bad) > 0 {
		a.emit(Message{Kind: MessageFail, Title: []string{fmt.Sprintf("%d of %d files could not be removed", len(bad), n)}, Notes: bad})
		return Silent(ExitFailure)
	}
	a.emit(Message{Kind: MessageOK, Title: []string{fmt.Sprintf("Removed %d leftover %s", len(out.Cleaned), plural(len(out.Cleaned), "file"))}})
	return nil
}

// noReport is the Reporter of a run whose checks cannot find drift (hoist clean).
type noReport struct{}

func (noReport) Forced([]deploy.State) {}
func (noReport) LeftoversKept(int)     {}
