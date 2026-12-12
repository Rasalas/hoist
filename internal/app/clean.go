package app

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"path/filepath"
	"strings"

	"github.com/rasalas/hoist/internal/config"
	"github.com/rasalas/hoist/internal/deploy"
	"github.com/rasalas/hoist/internal/meta"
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
	// Prune also removes releases beyond keep_releases (release targets).
	Prune bool
	// Ignored removes ignored copies instead of leftovers (ADR 055). Paths
	// limit it; Force, ShowDiff and AllowMassDelete work as in a push.
	Ignored         bool
	Paths           []string
	Force           bool
	ShowDiff        bool
	AllowMassDelete bool
}

// Clean removes temp files that interrupted runs left on the server, or
// with Ignored the copies of ignored files (hoist clean).
func (a *App) Clean(ctx context.Context, o CleanOptions) error {
	p, err := a.LoadProject()
	if err != nil {
		return err
	}
	var saved *SavedPlan
	name := a.TargetName
	if o.Apply != "" {
		args := len(o.Paths)
		if o.Dir != "" {
			args++
		}
		if err := applyConflicts(o.Changed, args); err != nil {
			return err
		}
		if saved, err = a.loadPlan(p.Root, o.Apply, "clean"); err != nil {
			return err
		}
		if o.Ignored && !saved.Options.Ignored {
			return Usagef("plan %s was made by hoist clean without --ignored; apply it without the flag", saved.ID)
		}
		so := saved.Options
		o.Ignored, o.Paths, o.Force, o.AllowMassDelete = so.Ignored, so.Paths, so.Force, so.AllowMassDelete
		o.Dir = ""
		if len(saved.Options.Paths) == 1 {
			o.Dir = saved.Options.Paths[0]
		}
		if name == "" {
			name = saved.Target.Name
		}
		o.Prune = saved.Options.Prune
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
	if o.Ignored {
		if o.Prune {
			return Usagef("--ignored removes files the target ignores, --prune old releases; run them one after the other")
		}
		return a.cleanIgnored(ctx, s, o, saved)
	}
	if t.IsReleases() {
		if o.Dir != "" {
			return Usagef("on a release target hoist clean looks at the whole layout (staging folders, temp links, shared/, .hoist/); it takes no folder")
		}
		return a.cleanReleases(ctx, s, o, saved)
	}
	if o.Prune {
		return Usagef("--prune removes old releases; target %s deploys in place", t.Name)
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
	a.emit(PlanCard{Plan: plan, Asks: !yes && !o.DryRun && !o.Plan && len(found) > 0})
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
		Diff: func(bool, int) string { return "" },
		Card: func(sel Selection) Plan {
			p := plan
			p.Meta = []string{"below " + dir, ofAll(count(sel.Deletes), len(found), "file", "files")}
			return p
		}}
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

// cleanReleases removes what interrupted runs left on a release target and,
// with --prune, the releases beyond keep_releases.
func (a *App) cleanReleases(ctx context.Context, s *Session, o CleanOptions, saved *SavedPlan) error {
	t := s.Target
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
	a.emit(Busy{Text: "Looking for leftovers"})
	extra, kept, err := a.releaseExtras(ctx, c, t)
	if err != nil {
		a.emit(Idle{})
		return releaseErr(t, err)
	}
	run := a.newOp(s, c, "")
	run.prep, err = deploy.PrepareReleaseLeftovers(ctx, c, run.spec, o.Prune, t.Keep(), extra)
	a.emit(Idle{})
	if err != nil {
		a.targetCard(s, c.status())
		return releaseErr(t, err)
	}
	rs := run.prep.Release()
	a.targetCard(s, append(c.status(), releaseStatus(rs)...))
	found := run.prep.LeftoverEntries()
	plan := Plan{Title: "Leftovers", Flat: true, Empty: "No leftovers below " + t.RemoteRoot + "."}
	var old []bool // per row: an old release, not a leftover
	for _, e := range found {
		f := File{Path: run.relDir(e.Path), Change: Removed, Size: e.Size}
		_, release := deploy.IsReleaseFolder(t.RemoteRoot, e.Path)
		release = release && !meta.IsStaging(e.Name)
		if release || e.IsDir && !e.IsLink {
			f.Path += "/"
		}
		old = append(old, release)
		plan.Deletes = append(plan.Deletes, f)
	}
	releases := count(old)
	metaLine := func(sel []bool) []string { // nil counts every row
		on, onOld := 0, 0
		for i := range found {
			switch {
			case sel != nil && !sel[i]:
			case old[i]:
				onOld++
			default:
				on++
			}
		}
		m := []string{"below " + t.RemoteRoot}
		if n := len(found) - releases; n > 0 {
			m = append(m, ofAll(on, n, "leftover", "leftovers"))
		}
		if releases > 0 {
			m = append(m, ofAll(onOld, releases, "old release", "old releases")+fmt.Sprintf(" beyond keep_releases = %d", t.Keep()))
		}
		return m
	}
	plan.Meta = metaLine(nil)
	for _, e := range kept {
		plan.Notes = append(plan.Notes, muted("kept "+e.Path+"/", "the web folder hoist docroot replaced; hoist docroot --remove-old removes it"))
	}
	if !o.Prune && len(rs.Releases) > t.Keep() {
		plan.Notes = append(plan.Notes, muted(fmt.Sprintf("%d releases on the server, keep_releases = %d; --prune removes the oldest", len(rs.Releases), t.Keep())))
	}
	req := deploy.Request{Armed: true, Clean: true}
	finish := func(appr deploy.Approval, n int) error {
		out := deploy.Execute(ctx, appr, nil)
		return a.releaseCleanResult(out, n)
	}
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
		err = finish(appr, len(found))
		if run.prep.Executed() {
			a.RT.Plans(s.Project.Root).Remove(saved)
		}
		return err
	}
	a.emit(PlanCard{Plan: plan, Asks: !yes && !o.DryRun && !o.Plan && len(found) > 0})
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
		sp.Options.Prune = o.Prune
		return f.store(sp)
	}
	what := func(d int) string {
		if releases == 0 {
			return fmt.Sprintf("%d %s", d, plural(d, "leftover"))
		}
		return fmt.Sprintf("%d %s", d, plural(d, "leftover or old release", "leftovers and old releases"))
	}
	review := Review{Verb: "Remove", Target: t.Name, Env: EnvLabel(t), Plan: plan, Armed: true,
		Ask:  func(_, d int, _ int64) string { return "Remove " + what(d) + " on " + t.Name + "?" },
		Diff: func(bool, int) string { return "" },
		Card: func(sel Selection) Plan {
			p := plan
			p.Meta = metaLine(sel.Deletes)
			return p
		}}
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
	return finish(appr, len(appr.Leftovers()))
}

// releaseExtras are leftovers outside the release layout: PHP agent and
// OPcache scripts in the web root and what a failed hoist docroot --remove-old left. The
// docroot folders set aside are kept: only hoist docroot --remove-old
// removes them (ADR 041).
func (a *App) releaseExtras(ctx context.Context, c remote.Client, t *config.Target) (out, kept []remote.Entry, err error) {
	if es, err := c.List(ctx, t.WebRoot()); err == nil {
		for _, e := range es {
			if !e.IsDir && (meta.IsOpcacheScript(e.Name) || meta.IsAgentScript(e.Name)) {
				out = append(out, e)
			}
		}
	}
	if t.Docroot != "" {
		d := t.DocrootPath()
		if es, err := c.List(ctx, path.Dir(d)); err == nil {
			for _, e := range es {
				switch {
				case e.IsLink:
				case e.IsDir && meta.IsDocrootAside(path.Base(d), e.Name):
					e.Path = remote.Join(path.Dir(d), e.Name)
					kept = append(kept, e)
				case meta.IsLeftover(e.Name) && strings.HasPrefix(e.Name, "."+path.Base(d)+".hoist-old-"):
					e.Path = remote.Join(path.Dir(d), e.Name)
					out = append(out, e)
				}
			}
		}
	}
	return out, kept, nil
}

// releaseCleanResult reports what hoist clean removed on a release target.
func (a *App) releaseCleanResult(out deploy.Outcome, n int) error {
	if out.Err != nil && len(out.Cleaned) == 0 {
		return Failure(out.Err)
	}
	var bad []Note
	for _, w := range out.Warnings {
		bad = append(bad, badNote(w))
	}
	if len(bad) > 0 {
		a.emit(Message{Kind: MessageFail, Title: []string{fmt.Sprintf("%d of %d could not be removed", len(bad), n)}, Notes: bad})
		return Silent(ExitFailure)
	}
	a.emit(Message{Kind: MessageOK, Title: []string{fmt.Sprintf("Removed %d", len(out.Cleaned))}})
	return nil
}
