package app

import (
	"context"
	"fmt"
	"os"
	"slices"
	"strings"

	"github.com/rasalas/hoist/internal/config"
	"github.com/rasalas/hoist/internal/conflict"
	"github.com/rasalas/hoist/internal/deploy"
	"github.com/rasalas/hoist/internal/eol"
	"github.com/rasalas/hoist/internal/gitdiff"
	"github.com/rasalas/hoist/internal/meta"
	"github.com/rasalas/hoist/internal/remote"
)

// PushOptions are the flags of hoist push.
type PushOptions struct {
	Range     Range
	Paths     []string
	Delete    bool
	DryRun    bool
	Yes       bool
	TrustHost bool
	Force     bool
	ShowDiff  bool
	Clean     bool
	// WithIncludes is accepted for old scripts: include files are checked by default (ADR 029).
	WithIncludes bool
	NoIncludes   bool
	Fast         bool
	// AllowRisky keeps risky files selected on LIVE (ADR 033).
	AllowRisky bool
	// AllowMassDelete confirms more deletes than the target's limit (ADR 047).
	AllowMassDelete bool
	// AllowConflicts uploads files with unresolved conflict markers (ADR 058).
	AllowConflicts bool
	Plan           bool
	Apply          string
	// NoCache starts the build without the kept composer/npm caches.
	NoCache bool
	// Changed lists flags given besides --apply; --apply refuses them.
	Changed []string
}

// Push uploads what changed since the base (hoist push).
func (a *App) Push(ctx context.Context, o PushOptions) error {
	if o.Apply != "" {
		return a.applyPush(ctx, o)
	}
	if o.Plan && o.DryRun {
		return Usagef("--plan connects and checks the server; it does not combine with --dry-run")
	}
	pl, err := a.newPlanned(o.Range, o.Paths)
	if err != nil {
		return err
	}
	defer pl.close()
	if o.WithIncludes && o.NoIncludes {
		return Usagef("--with-includes and --no-includes contradict each other")
	}
	pl.noIncludes, pl.fast = o.NoIncludes, o.Fast
	release := deploy.IsWholeRelease(pl.sess.Strategy)
	if o.DryRun && release {
		return Usagef("a release is compared with the live release on the server; use --plan to see it without changing anything")
	}
	if o.DryRun {
		return a.dryRun(pl, o)
	}
	if err := a.confirmable("push", pl.sess.Target.IsLive(), o.Yes, o.Plan, a.asks()); err != nil {
		return err
	}
	if release {
		return a.pushRelease(ctx, pl, o, nil)
	}
	return a.pushRun(ctx, pl, o, nil)
}

// asks reports whether a person can answer this run's questions.
func (a *App) asks() bool {
	_, nobody := a.Ask.(Nobody)
	return !nobody
}

func (a *App) dryRun(pl *planned, o PushOptions) error {
	if pl.rf.Since == "remote" {
		return Usagef("--dry-run never connects, so it cannot read the deploy marker; use hoist status --since remote")
	}
	if err := pl.build(); err != nil {
		return err
	}
	rep := a.newRunReport("push", pl.sess)
	rep.PlanReport = pl.report("push")
	rep.Result = "dry-run"
	a.header("push", pl.sess, "dry run")
	a.targetCard(pl.sess, offlineStatus(pl))
	notes := planNotes(pl, nil)
	if !pl.noIncludes && pl.rng != nil && len(pl.sess.Target.Include) > 0 {
		notes = append(notes, muted("include files are compared with the server only when hoist connects; the dry run leaves them out"))
	}
	plan := offlinePlan(pl, o.Delete, o.AllowRisky, notes)
	rep.Conflicts = rowConflicts(plan)
	a.emit(PlanCard{Plan: plan})
	a.emit(Remark{Text: "Dry run: nothing was uploaded or deleted."})
	a.emit(Report{Doc: rep})
	return nil
}

// pushOp prepares a push: read the marker, plan, inspect.
func (a *App) pushOp(ctx context.Context, pl *planned, c remote.Client) (*op, error) {
	if err := pl.readMarker(ctx, c); err != nil {
		return nil, Failure(err)
	}
	if err := pl.build(); err != nil {
		return nil, err
	}
	if err := pl.loadPulled(); err != nil {
		return nil, Failure(err)
	}
	if err := pl.checkIncludes(ctx, c); err != nil {
		return nil, Failure(err)
	}
	pl.addPulled() // before the overlay: the merged file wins over the committed version
	if err := pl.addOverlay(); err != nil {
		return nil, Failure(err)
	}
	if err := pl.dropGone(ctx, c); err != nil {
		return nil, Failure(err)
	}
	o := a.newOp(pl.sess, c, deploy.KindDeploy)
	o.spec.Uploads = append(append(append([]deploy.Item{}, pl.plan.Uploads...), pl.includes...), pl.overlayItems(deploy.Upload)...)
	o.spec.Deletes = append(append(append([]deploy.Item{}, pl.plan.Deletes...), pl.includeDeletes...), pl.overlayItems(deploy.Delete)...)
	if err := pl.markDirty(o.spec.Uploads); err != nil {
		return nil, Failure(err)
	}
	o.spec.PrevMarker = pl.markerRaw
	branch := ""
	if pl.repo != nil {
		branch = pl.repo.Branch(pl.app.RT.Getenv)
	}
	hooks, err := a.fileHooks(pl.sess, c, o, config.HookBeforeSwitch, config.HookAfterSwitch, pl.head(), branch)
	if err != nil {
		return nil, err
	}
	o.spec.Hooks = hooks
	o.spec.CaseTwin = pl.mapper.CaseTwin
	o.spec.Includes, o.spec.IncludesRaw, o.spec.IncludesKnown = pl.state.Includes, pl.state.IncludesRaw, pl.markerRead
	if pl.rng != nil || pl.mode == modeAll {
		o.spec.Commit = pl.head()
	}
	o.spec.BaseCommit = pl.baseCommit()
	o.baseLabel = "base " + gitdiff.Short(o.spec.BaseCommit)
	var blobs *gitdiff.Blobs
	if pl.repo != nil && o.spec.BaseCommit != "" {
		b, err := pl.repo.OpenBlobs()
		if err != nil {
			return nil, Failure(err)
		}
		blobs = b
		defer blobs.Close()
	}
	o.spec.Base, o.baseNote = pl.baseFunc(blobs)
	o.spec.Pulled, o.spec.PulledCopy = pulledSums(pl.pulled), a.pulls(pl.sess.Project.Root).Copy
	o.kept = keptPaths(pl.pulled)
	o.spec.Marker = func(in deploy.MarkerInput) ([]byte, bool) { return pl.pushMarker(in), false }
	o.spec.DeleteLimit = pl.deleteLimit()
	o.spec.Conflicts = pl.checkConflicts
	if pl.empty() && len(pl.overlayGone) == 0 {
		return o, nil
	}
	if err := o.inspect(ctx, a.checkProgress); err != nil {
		return nil, Failure(err)
	}
	pl.includes = nil
	for _, it := range o.uploads() {
		if it.Include {
			pl.includes = append(pl.includes, it)
		}
	}
	return o, nil
}

// metaPending reports whether a run of nothing still has something to
// record: include files the manifest lacks (ADR 029), or overlay paths the
// server has in their committed version or no longer has (ADR 036).
func (pl *planned) metaPending(o *op) bool {
	if o.prep == nil {
		return false
	}
	return o.prep.IncludesPending() || pl.pushMarker(deploy.MarkerInput{Planned: o.uploads(), Identical: o.identical(), PlannedDeletes: o.deletes()}) != nil
}

// recordMeta writes the include manifest and the marker's overlay without
// changing a site file (deploy.AuthorizeMeta).
func (a *App) recordMeta(ctx context.Context, o *op, pl *planned, rep *RunReport) {
	appr, err := deploy.AuthorizeMeta(o.prep)
	if err != nil {
		rep.Warnings = append(rep.Warnings, err.Error())
		return
	}
	out := o.execute(ctx, appr, nil)
	for _, w := range out.Warnings {
		rep.Warnings = append(rep.Warnings, w)
		a.emit(Warn{Text: w, Now: true})
	}
	if out.Includes != nil {
		rep.IncludesWritten = true
		n := len(out.Includes.Files)
		a.emit(Remark{Text: fmt.Sprintf("Recorded %d include %s in the server's include manifest.", n, plural(n, "file")), Gap: true})
	}
	if out.MarkerChanged {
		rep.MarkerWritten = true
		rep.Written, _ = meta.ParseMarker(out.Marker)
		var dropped []string
		for _, p := range pl.marker.Overlay {
			if rep.Written == nil || !slices.Contains(rep.Written.Overlay, p) {
				dropped = append(dropped, p)
			}
		}
		text := "Updated the deploy marker's list of files uploaded uncommitted."
		if len(dropped) > 0 {
			text = "The deploy marker no longer lists " + strings.Join(dropped, ", ") + " as uploaded uncommitted: the server has the committed version, or not the file."
		}
		a.emit(Remark{Text: text, Gap: true})
	}
}

// checkProgress is the Busy line while Inspect backs up server files.
func (a *App) checkProgress(done, total int) {
	a.emit(Busy{Text: "Backing up and checking server files", Done: done, Total: total})
}

// pushRun connects, shows the plan and uploads. With a saved plan (apply)
// it runs that plan without asking.
func (a *App) pushRun(ctx context.Context, pl *planned, po PushOptions, saved *SavedPlan) error {
	t := pl.sess.Target
	rep := a.newRunReport("push", pl.sess)
	rep.PlanReport = pl.report("push")
	a.header("push", pl.sess)
	c, err := a.connect(ctx, t, po.TrustHost)
	if err != nil {
		return a.fail(rep, Failure(err))
	}
	defer c.Close()
	if !po.Plan { // --plan changes nothing; --apply takes the lock
		release, err := a.lockRun(ctx, pl.sess, c, "push")
		if err != nil {
			a.emit(Idle{})
			a.targetCard(pl.sess, c.status())
			return a.lockedOut(rep, err)
		}
		defer release()
	}
	a.emit(Busy{Text: "Reading the deploy marker"})
	o, err := a.pushOp(ctx, pl, c)
	a.emit(Idle{})
	a.targetCard(pl.sess, append(append(c.status(), markerNotes(pl.marker, pl.markerRead)...), a.foreignLock(pl.state.Lock)...))
	if saved != nil && pl.markerRead && deploy.MarkerSum(pl.markerRaw) != saved.Marker {
		// A new marker moves the base, so check it before the plan is compared.
		return a.planDrifted(rep, saved, "the deploy marker changed")
	}
	if saved != nil && pl.markerRead && deploy.MarkerSum(pl.state.IncludesRaw) != saved.Includes {
		// The include manifest decides which include files are candidates.
		return a.planDrifted(rep, saved, "the include manifest changed")
	}
	if err != nil {
		return a.fail(rep, err)
	}
	defer func() { a.settlePulled(pl, o, rep.Files) }()
	rep.PlanReport = pl.report("push")
	if o.prep != nil {
		rep.Deletes = append(rep.Deletes, o.prep.Paired()...)
		rep.CaseClashes = o.prep.CaseClashes()
		for _, c := range rep.CaseClashes {
			rep.Warnings = append(rep.Warnings, caseClash(c))
		}
	}
	f := &flow{a: a, command: "push", pl: pl, o: o, rep: rep, verb: "Upload", prep: "to", armed: po.Delete, force: po.Force, allowRisky: po.AllowRisky,
		allowMassDelete: po.AllowMassDelete, allowConflicts: po.AllowConflicts, committed: func(rel string) bool { return pl.fromCommit[rel] },
		yes: po.Yes && !t.IsLive(), clean: po.Clean, showDiff: po.ShowDiff,
		plan: Plan{Title: "Plan", Meta: rangeMeta(pl), Notes: planNotes(pl, o)}}
	asked := !f.yes && !po.Plan && saved == nil && a.asks()
	f.plan.Notes = append(f.plan.Notes, pl.overlayNotes(asked, false)...)
	if asked && pl.repo != nil && o.prep != nil {
		f.pull = a.newReviewPull(pl, o)
		defer f.pull.close()
	}
	if n := len(pl.overlayItems(deploy.Delete)); n > 0 && asked {
		// Leaving them unselected is a choice the run records.
		f.extra = 1
		f.ask = func(files, deletes int, size int64) string {
			if files+deletes == 0 {
				return fmt.Sprintf("Leave %d %s not in git on %s and stop offering %s?", n, plural(n, "file"), t.Name, plural(n, "it", "them"))
			}
			return f.defaultQuestion(files, deletes)
		}
	}
	if saved != nil && pl.empty() {
		return a.done(rep, saved.stale("there is nothing to upload any more"))
	}
	if pl.empty() {
		f.plan.Empty = "Nothing to hoist: no changes in " + rangeLabel(pl) + "."
		f.printPlan()
		rep.Result = "nothing"
		if o.prep != nil {
			defer o.discard()
			// Include files the server already has are still recorded.
			if !po.Plan && pl.metaPending(o) {
				a.recordMeta(ctx, o, pl, rep)
			}
		}
		return a.done(rep, nil)
	}
	defer o.discard()
	rep.Backup = o.backupID()
	for _, it := range o.identical() {
		rep.Identical = append(rep.Identical, it.Rel)
	}
	if o.baseNote != "" {
		rep.Warnings = append(rep.Warnings, o.baseNote)
	}
	if saved != nil {
		return saved.apply(ctx, f)
	}
	if len(o.uploads())+len(o.deletes()) == 0 {
		f.plan.Empty = "Nothing to hoist: the server already has every planned file. The deploy marker was not changed."
		f.printPlan()
		rep.Result = "nothing"
		if !po.Plan && pl.metaPending(o) {
			a.recordMeta(ctx, o, pl, rep)
		}
		return a.done(rep, nil)
	}
	if po.Plan {
		return f.savePlan(pl)
	}
	appr, err := f.confirm(ctx)
	if err != nil {
		return a.done(rep, err)
	}
	if ups, dels := appr.Selection(); len(ups)+len(dels) == 0 {
		if appr.Confirmed() == deploy.ConfirmInteractive && len(pl.overlayItems(deploy.Delete)) > 0 {
			return f.execute(ctx, appr) // a person left them on the server: the marker stops listing them
		}
		a.emit(Remark{Text: nothingSelected(o), Gap: true})
		rep.Result = "nothing"
		if pl.metaPending(o) {
			a.recordMeta(ctx, o, pl, rep)
		}
		return a.done(rep, nil)
	}
	return f.execute(ctx, appr)
}

// nothingSelected explains an empty selection.
func nothingSelected(o *op) string {
	for _, it := range o.deletes() {
		if !it.Overlay {
			return "Nothing selected; nothing changed. Pass --delete to delete the files listed above."
		}
	}
	return "Nothing selected; nothing changed."
}

// applyConflicts rejects flags that would change a saved plan.
func applyConflicts(changed []string, paths int) error {
	var bad []string
	for _, f := range changed {
		bad = append(bad, "--"+f)
	}
	if paths > 0 {
		bad = append(bad, "paths")
	}
	if len(bad) > 0 {
		return Usagef("--apply runs the saved plan as it is; %s cannot change it (run --plan again instead)", strings.Join(bad, ", "))
	}
	return nil
}

// applyPush runs a plan saved by hoist push --plan.
func (a *App) applyPush(ctx context.Context, po PushOptions) error {
	p, err := a.LoadProject()
	if err != nil {
		return err
	}
	if err := applyConflicts(po.Changed, len(po.Paths)); err != nil {
		return err
	}
	sp, err := a.loadPlan(p.Root, po.Apply, "push")
	if err != nil {
		return err
	}
	o := sp.Options
	po.Force, po.Clean, po.Delete, po.AllowRisky, po.AllowMassDelete = o.Force, o.Clean, sp.Armed, o.AllowRisky, o.AllowMassDelete
	po.AllowConflicts = o.AllowConflicts
	name := a.TargetName
	if name == "" {
		name = sp.Target.Name
	}
	s, err := a.session(p, name)
	if err != nil {
		return err
	}
	pl, err := a.plannedFor(s, Range{Since: o.Since, SinceDate: o.SinceDate, Uncommitted: o.Uncommitted, All: o.All}, o.Paths)
	if err != nil {
		return err
	}
	defer pl.close()
	pl.noIncludes, pl.fast = o.NoIncludes, o.Fast
	if err := sp.checkTarget(pl.sess.Target); err != nil {
		return err
	}
	if head := pl.head(); sp.Head != "" && head != sp.Head {
		return sp.stale("HEAD moved from %s to %s", gitdiff.Short(sp.Head), gitdiff.Short(head))
	}
	if deploy.IsWholeRelease(pl.sess.Strategy) {
		return a.pushRelease(ctx, pl, po, sp)
	}
	return a.pushRun(ctx, pl, po, sp)
}

// rangeMeta is the plan card's context: the commit range or mode.
func rangeMeta(pl *planned) []string {
	switch pl.mode {
	case modePaths:
		return []string{"explicit paths"}
	case modeAll:
		return []string{"all files"}
	}
	r := pl.rng
	if r == nil {
		return nil
	}
	what := gitdiff.Short(pl.head())
	if pl.rf.Uncommitted {
		what = "working tree"
	}
	return []string{gitdiff.Short(r.Base) + ".." + what, fmt.Sprintf("%d %s", r.Commits, plural(r.Commits, "commit"))}
}

// planNotes are the lines below the plan rows.
func planNotes(pl *planned, o *op) []Note {
	var notes []Note
	if o != nil && o.prep != nil {
		if n := len(o.identical()); n > 0 {
			notes = append(notes, muted(fmt.Sprintf("%d %s already identical on the server and not listed", n, plural(n, "file is", "files are"))))
		}
	}
	if o != nil && o.baseNote != "" {
		notes = append(notes, warnNote(o.baseNote))
	}
	if n := len(pl.dirty); n > 0 {
		notes = append(notes, muted(fmt.Sprintf("%d uncommitted %s not in this plan (--uncommitted includes them)", n, plural(n, "file"))))
	}
	if pl.dirtyPlanned > 0 {
		notes = append(notes, muted(fmt.Sprintf("%d planned %s uncommitted edits; the working-tree version is uploaded", pl.dirtyPlanned, plural(pl.dirtyPlanned, "file has", "files have"))))
	}
	notes = append(notes, includeNotes(pl)...)
	if o != nil && o.prep != nil {
		if dirs := o.prep.EmptiedDirs(o.uploads(), o.deletes()); len(dirs) > 0 {
			notes = append(notes, muted(emptiedNote(o, dirs)))
		}
		for _, c := range o.prep.CaseClashes() {
			notes = append(notes, warnNote(caseClash(c)))
		}
	}
	sk := pl.plan.Skipped
	for i, s := range sk {
		if i == 5 {
			notes = append(notes, muted(fmt.Sprintf("and %d more skipped", len(sk)-5)))
			break
		}
		notes = append(notes, muted("skipped "+s.Path+" ("+s.Reason+")"))
	}
	return notes
}

// emptiedNote names the folders the include deletes leave empty.
func emptiedNote(o *op, dirs []string) string {
	var names []string
	for i, d := range dirs {
		if i == 3 {
			names = append(names, fmt.Sprintf("and %d more", len(dirs)-3))
			break
		}
		names = append(names, o.relDir(d)+"/")
	}
	n := len(dirs)
	return fmt.Sprintf("the deletes leave %d %s empty, removed with them: %s", n, plural(n, "folder"), strings.Join(names, ", "))
}

// riskyNotes count the risky uploads and the ones left out.
func riskyNotes(files []File, live bool, how string) []Note {
	n, left := 0, 0
	for _, f := range files {
		if f.Risky != "" {
			n++
			if f.Off {
				left++
			}
		}
	}
	if n == 0 {
		return nil
	}
	what := fmt.Sprintf("%d risky %s", n, plural(n, "file"))
	if left > 0 {
		if left < n {
			what = fmt.Sprintf("%d of %d risky files", left, n)
		}
		what += " left out"
		if live {
			what += " on LIVE"
		}
		return []Note{warnNote(what + ": they rarely belong on a web server; " + how + " selects them")}
	}
	return []Note{warnNote(what + ": they rarely belong on a web server; check before uploading")}
}

func caseClash(pair string) string {
	return "the server would have " + pair + ", which differ only in case"
}

// includeNotes say how include files were compared.
func includeNotes(pl *planned) []Note {
	var notes []Note
	ic := pl.incl
	if ic.Damaged != "" {
		notes = append(notes, warnNote("ignoring the include manifest: "+ic.Damaged))
	}
	switch ic.Mode {
	case includesManifest:
		if ic.Unchanged > 0 {
			notes = append(notes, muted(fmt.Sprintf("%d include %s unchanged since hoist uploaded them", ic.Unchanged, plural(ic.Unchanged, "file"))))
		}
		if n := len(ic.Tampered); n > 0 {
			notes = append(notes, warnNote(fmt.Sprintf("%d include %s changed size or time on the server since hoist uploaded them; compared by content", n, plural(n, "file"))))
		}
	case includesCompare:
		notes = append(notes, infoNote("no include manifest on the server yet: include files were compared with the server's files; hoist records them with this push"))
	}
	if n := len(pl.includeDeletes); n > 0 {
		notes = append(notes, muted(fmt.Sprintf("%d include %s that hoist uploaded %s gone locally", n, plural(n, "file"), plural(n, "is", "are"))))
	}
	return notes
}

// offlineStatus is the target card's status line without a connection.
func offlineStatus(pl *planned) []Note {
	parts := []Note{muted("auth: " + authLabel(pl.sess.Target))}
	switch {
	case pl.marker != nil || pl.markerRead:
		parts = append(parts, markerNotes(pl.marker, pl.markerRead)...)
	case pl.mode == modeMergeBase:
		parts = append(parts, muted("deploy marker not read (offline)"))
	}
	return parts
}

// offlinePlan is the plan as git sees it: line counts against the base commit.
func offlinePlan(pl *planned, armed, allowRisky bool, notes []Note) Plan {
	p := Plan{Title: "Plan", Meta: rangeMeta(pl), Notes: notes, Summary: true}
	var blobs *gitdiff.Blobs
	if pl.repo != nil && pl.baseCommit() != "" {
		if b, err := pl.repo.OpenBlobs(); err == nil {
			blobs = b
			defer blobs.Close()
		}
	}
	base, _ := pl.baseFunc(blobs)
	for _, it := range pl.plan.Uploads {
		f := File{Path: it.Rel, Size: it.Size, Include: it.Include, Change: Modified, Risky: it.Risky,
			Off: it.Risky != "" && pl.sess.Target.IsLive() && !allowRisky}
		switch it.Kind {
		case gitdiff.Added:
			f.Change = Added
		case gitdiff.Renamed:
			f.Change, f.OldPath = Renamed, it.OldRel
		}
		if !it.Include && it.Size <= maxCountSize {
			if local, err := os.ReadFile(it.Local); err == nil {
				e, _ := base(it)
				f.Add, f.Del, f.Lines = gitdiff.Count(e.Content, local)
				f.LineEndings = eol.Only(e.Content, local)
				if pl.checkConflicts(it) {
					f.Conflict = conflict.Line(local)
				}
			}
		}
		p.Files = append(p.Files, f)
	}
	for _, it := range pl.overlayItems(deploy.Upload) {
		f := File{Path: it.Rel, Size: it.Size, Change: Modified, Risky: it.Risky, Overlay: true,
			Off: it.Risky != "" && pl.sess.Target.IsLive() && !allowRisky}
		if it.Size <= maxCountSize && pl.checkConflicts(it) {
			f.Conflict, _ = conflict.File(it.Local)
		}
		p.Files = append(p.Files, f)
	}
	for _, it := range append(append([]deploy.Item{}, pl.plan.Deletes...), pl.overlayItems(deploy.Delete)...) {
		f := File{Path: it.Rel, Change: Removed, Off: (!armed && it.CaseOf == "") || it.Overlay, CaseOf: it.CaseOf, Overlay: it.Overlay}
		if e, err := base(it); err == nil && e.Content != nil {
			_, f.Del, f.Lines = gitdiff.Count(e.Content, nil)
			f.Size = e.Size
		}
		p.Deletes = append(p.Deletes, f)
	}
	if armable(p.Deletes) > 0 {
		p.DeleteNote = "stays on the server unless deletes are armed (--delete)"
	}
	if pl.empty() {
		p.Empty = "Nothing to hoist: no changes in " + rangeLabel(pl) + "."
	}
	p.Notes = append(riskyNotes(p.Files, pl.sess.Target.IsLive(), "--allow-risky"), p.Notes...)
	if n := len(rowConflicts(p)); n > 0 {
		p.Notes = append([]Note{badNote(conflictTitle(n) + ": a push stops until " + plural(n, "it is", "they are") + " resolved")}, p.Notes...)
	}
	return p
}

// rowConflicts are the rows of a plan with unresolved conflict markers.
func rowConflicts(p Plan) []ConflictFile {
	var out []ConflictFile
	for _, f := range p.Files {
		if f.Conflict > 0 {
			out = append(out, ConflictFile{Path: f.Path, Line: f.Conflict})
		}
	}
	return out
}

// rangeLabel describes the base and range in one line.
func rangeLabel(pl *planned) string {
	r := pl.rng
	switch pl.mode {
	case modePaths:
		return "explicit paths"
	case modeAll:
		return "all files below the local root"
	}
	what := "HEAD"
	if pl.rf.Uncommitted {
		what = "uncommitted"
	}
	n := fmt.Sprintf("%d %s", r.Commits, plural(r.Commits, "commit"))
	switch pl.mode {
	case modeMarker:
		return fmt.Sprintf("%s..%s (%s since the deployed commit)", gitdiff.Short(r.Base), what, n)
	case modeDate:
		return fmt.Sprintf("%s..%s (%s; last commit %s: %s)", gitdiff.Short(r.Base), what, n, r.BaseRef, pl.repo.Describe(r.Base))
	}
	return fmt.Sprintf("%s..%s (%s, merge-base %s)", r.BaseRef, what, n, gitdiff.Short(r.Base))
}

// report describes the plan for the result document.
func (pl *planned) report(command string) PlanReport {
	r := PlanReport{Command: command, Target: pl.sess.Target, MarkerChecked: pl.markerRead, Marker: pl.marker,
		Uploads: pl.plan.Uploads, Deletes: append(append([]deploy.Item{}, pl.plan.Deletes...), pl.includeDeletes...), Skipped: pl.plan.Skipped,
		Includes: pl.includes, Overlay: pl.overlay}
	if pl.incl.Mode != "" {
		ic := pl.incl
		r.IncludeCheck = &ic
	}
	r.Base = &Base{Mode: pl.mode}
	if rg := pl.rng; rg != nil {
		r.Base.Ref, r.Base.Commit, r.Base.Head, r.Base.Commits, r.Base.Exact = rg.BaseRef, rg.Base, rg.Head, rg.Commits, rg.Exact
	}
	return r
}
