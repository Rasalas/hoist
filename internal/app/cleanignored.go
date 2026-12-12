package app

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/rasalas/hoist/internal/deploy"
	"github.com/rasalas/hoist/internal/gitdiff"
	"github.com/rasalas/hoist/internal/meta"
	"github.com/rasalas/hoist/internal/remote"
	"github.com/rasalas/hoist/internal/ui/format"
)

// ignoredDrift is the reason a copy with other content stays.
const ignoredDrift = "no commit has this content; it may have been edited on the server"

// base expects any content the file had in git, or what hoist recorded as
// uploaded uncommitted: removing it loses nobody's edit.
func (f *ignoredFiles) base(pl *planned, blobs *gitdiff.Blobs) deploy.BaseFunc {
	rec := pl.marker.OverlayEntries()
	return func(it deploy.Item) (deploy.Expect, error) {
		ids := f.versions[it.Rel]
		if len(ids) == 0 {
			return deploy.Expect{}, fmt.Errorf("git has no version of %s", it.Rel)
		}
		data, err := blobs.ByID(ids[0])
		if err != nil {
			return deploy.Expect{}, err
		}
		x := deploy.ExpectContent(data)
		if e, ok := rec[it.Rel]; ok {
			if o := pl.overlayExpect(it, e); o.Known {
				if o.Content == nil {
					o.Content = data
				}
				x = o
			}
		}
		x.Differs = ignoredDrift
		x.Earlier = func(match func([]byte) bool) error {
			for _, id := range ids {
				b, err := blobs.ByID(id)
				if err != nil {
					return err
				}
				if match(b) {
					return nil
				}
			}
			return nil
		}
		return x, nil
	}
}

// ignoredDigest covers the settings that decide which files are ignored copies.
func (pl *planned) ignoredDigest() string {
	t := pl.sess.Target
	file := t.IgnoreFile
	if file == "" {
		file = ".gitignore"
	}
	if !filepath.IsAbs(file) {
		file = filepath.Join(pl.sess.Project.Root, file)
	}
	content, _ := os.ReadFile(file)
	raw, _ := json.Marshal([]any{t.Ignore, t.Include, t.LocalRoot, t.IsReleases(), content})
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// cleanIgnored removes ignored copies through the gate (hoist clean --ignored).
func (a *App) cleanIgnored(ctx context.Context, s *Session, o CleanOptions, saved *SavedPlan) error {
	t := s.Target
	if o.Plan && o.DryRun {
		return Usagef("--plan saves the plan, --dry-run only shows it; use one of them")
	}
	inScope, scope, err := cleanScope(o.Paths)
	if err != nil {
		return err
	}
	pl, err := a.plannedFor(s, Range{}, nil)
	if err != nil {
		return err
	}
	defer pl.close()
	head := pl.head()
	if head == "" {
		return Usagef("hoist clean --ignored removes only files that git knows; this is not a git repository with a commit")
	}
	if saved != nil {
		if head != saved.Head {
			return saved.stale("HEAD moved from %s to %s", gitdiff.Short(saved.Head), gitdiff.Short(head))
		}
		if pl.ignoredDigest() != saved.ConfigDigest {
			return saved.stale("the ignore rules of %s changed", t.Name)
		}
	}
	rep := a.newRunReport("clean", s)
	if len(t.Ignore) == 0 {
		a.header("clean", s, "ignored files")
		a.emit(PlanCard{Plan: Plan{Title: ignoredTitle, Empty: "Nothing to remove: target " + t.Name + " has no ignore patterns."}})
		rep.Result = "nothing"
		return a.done(rep, nil)
	}
	if t.IsReleases() {
		return a.ignoredInReleases(ctx, pl, o, inScope, rep)
	}
	if err := a.confirmable("clean --ignored", t.IsLive(), o.Yes, o.Plan || o.DryRun || saved != nil, a.asks()); err != nil {
		return err
	}

	a.header("clean", s, "ignored files")
	defer a.emit(Idle{})
	c, err := a.connect(ctx, t, o.TrustHost)
	if err != nil {
		return a.fail(rep, Failure(err))
	}
	defer c.Close()
	if !o.Plan && !o.DryRun {
		release, err := a.lockRun(ctx, s, c, "clean")
		if err != nil {
			a.emit(Idle{})
			a.targetCard(s, c.status())
			return a.lockedOut(rep, err)
		}
		defer release()
	}
	a.emit(Busy{Text: "Reading the deploy marker"})
	err = pl.readMarker(ctx, c)
	a.emit(Idle{})
	a.targetCard(s, append(append(c.status(), markerNotes(pl.marker, pl.markerRead)...), a.foreignLock(pl.state.Lock)...))
	if err != nil {
		return a.fail(rep, Failure(err))
	}
	rep.MarkerChecked, rep.Marker = true, pl.marker
	if saved != nil && deploy.MarkerSum(pl.markerRaw) != saved.Marker {
		return a.planDrifted(rep, saved, "the deploy marker changed")
	}
	if saved != nil && deploy.MarkerSum(pl.state.IncludesRaw) != saved.Includes {
		return a.planDrifted(rep, saved, "the include manifest changed")
	}
	a.emit(Busy{Text: "Looking for ignored files from git"})
	files, err := pl.ignoredFiles(inScope)
	if err != nil {
		return a.fail(rep, Failure(err))
	}
	copies, err := files.find(ctx, c, pl, t.LiveRoot())
	if err != nil {
		return a.fail(rep, Failure(err))
	}
	rep.Deletes = copies.Found
	if saved != nil {
		if msg := otherFiles(saved.Deletes, copies.Found); msg != "" {
			return a.planDrifted(rep, saved, msg)
		}
	}
	plan := Plan{Title: ignoredTitle, Meta: []string{"in git, ignored by " + t.Name}}
	for _, cl := range copies.Clashes {
		text := clashText(cl)
		rep.Warnings = append(rep.Warnings, text)
		plan.Notes = append(plan.Notes, warnNote(text))
	}
	if n := copies.Others; n > 0 {
		plan.Notes = append(plan.Notes, muted(fmt.Sprintf("%d other %s there %s the ignore patterns too but %s not from git; %s", n, plural(n, "file"),
			plural(n, "matches", "match"), plural(n, "is", "are"), plural(n, "it stays", "they stay"))))
	}
	if len(copies.Found) == 0 {
		a.emit(Idle{})
		plan.Empty = "Nothing to remove: the server has no file from git that " + t.Name + " ignores" + below(scope) + "."
		a.emit(PlanCard{Plan: plan})
		rep.Result = "nothing"
		return a.done(rep, nil)
	}

	blobs, err := pl.repo.OpenBlobs()
	if err != nil {
		return a.fail(rep, Failure(err))
	}
	defer blobs.Close()
	run := a.newOp(s, c, deploy.KindClean)
	run.baseLabel = "git"
	run.spec.Deletes, run.spec.Base = copies.Found, files.base(pl, blobs)
	run.spec.PrevMarker = pl.markerRaw
	run.spec.Includes, run.spec.IncludesRaw, run.spec.IncludesKnown = pl.state.Includes, pl.state.IncludesRaw, true
	// The deployed commit stays; only a removed path leaves the list of uncommitted uploads.
	run.spec.Marker = func(in deploy.MarkerInput) ([]byte, bool) {
		if pl.marker == nil {
			return nil, false
		}
		rec := pl.recorded()
		next := rec.Next(in, nil)
		if next.Equal(rec) {
			return nil, false
		}
		return pl.overlayMarker(next), false
	}
	if lim := pl.deleteLimit(); lim != nil {
		if lim.Total > 0 {
			lim.Total += len(copies.Found)
		}
		run.spec.DeleteLimit = lim
	}
	if err := run.inspect(ctx, a.checkProgress); err != nil {
		return a.fail(rep, Failure(err))
	}
	a.emit(Idle{})
	defer run.discard()
	rep.Backup = run.backupID()

	f := &flow{a: a, command: "clean", flag: " --ignored", o: run, rep: rep, verb: "Remove", prep: "on", armed: true, force: o.Force,
		allowMassDelete: o.AllowMassDelete, yes: o.Yes && !t.IsLive(), showDiff: o.ShowDiff, plan: plan,
		planOpts: &PlanOptions{Paths: scope, Ignored: true},
		saved:    func(sp *SavedPlan) { sp.Head, sp.ConfigDigest = head, pl.ignoredDigest() },
		ask: func(_, n int, _ int64) string {
			return fmt.Sprintf("Remove %d ignored %s on %s?", n, plural(n, "file"), t.Name)
		}}
	asked := !f.yes && !o.Plan && !o.DryRun && saved == nil && a.asks()
	gone := 0
	for _, it := range copies.Found {
		if it.Gone {
			gone++
		}
	}
	if gone > 0 {
		how := "only a person removes " + plural(gone, "it", "them") + ", in the review"
		if asked {
			how = "removed only if selected on " + plural(gone, "its", "their") + " own row"
		}
		f.plan.Notes = append(f.plan.Notes, warnNote(fmt.Sprintf("%d %s no longer in git: %s", gone, plural(gone, "file is", "files are"), how)))
	}
	switch {
	case saved != nil:
		return saved.apply(ctx, f)
	case o.DryRun:
		f.prepare()
		f.printPlan()
		for _, st := range run.prep.Drift(nil, run.deletes()) {
			rep.Drift = append(rep.Drift, Drift{st.Item.Rel, st.Drift})
			if d := run.diff(st); o.ShowDiff && d != "" {
				a.emit(Diff{Text: d})
			}
		}
		a.emit(Remark{Text: "Dry run: nothing was removed."})
		rep.Result = "dry-run"
		return a.done(rep, nil)
	case gone == len(copies.Found) && !asked:
		f.prepare()
		f.printPlan()
		a.emit(Remark{Text: "Nothing was removed: every file found needs a person in a terminal.", Gap: true})
		rep.Result = "nothing"
		return a.done(rep, nil)
	case o.Plan:
		return f.savePlan(nil)
	}
	appr, err := f.confirm(ctx)
	if err != nil {
		return a.done(rep, err)
	}
	if _, dels := appr.Selection(); len(dels) == 0 {
		a.emit(Remark{Text: "Nothing selected; nothing changed.", Gap: true})
		rep.Result = "nothing"
		return a.done(rep, nil)
	}
	return f.execute(ctx, appr)
}

const ignoredTitle = "Ignored files"

// cleaning reports whether the flow removes ignored copies.
func (f *flow) cleaning() bool { return f.o.spec.Kind == deploy.KindClean }

// deleteSummary counts the files that go: "3 files", "1.2 KB".
func (f *flow) deleteSummary() []string {
	n, size := 0, int64(0)
	for _, d := range f.deletes {
		if !d.Off {
			n, size = n+1, size+d.Size
		}
	}
	return []string{fmt.Sprintf("%d %s", n, plural(n, "file")), format.Size(size)}
}

func clashText(c deploy.CaseClash) string {
	return c.Rel + " stays: the server may take it for " + c.Deployed + ", which hoist deploys"
}

// below names a scope: " at or below docs, docker".
func below(scope []string) string {
	if len(scope) == 0 {
		return ""
	}
	return " at or below " + strings.Join(scope, ", ")
}

// otherFiles compares a plan's files with the ones found now; "" when they are the same.
func otherFiles(planned []deploy.PlanItem, found []deploy.Item) string {
	now := map[string]bool{}
	for _, it := range found {
		now[it.Rel] = true
	}
	var gone, added []string
	for _, p := range planned {
		if !now[p.Path] {
			gone = append(gone, p.Path)
		}
		delete(now, p.Path)
	}
	added = slices.Sorted(maps.Keys(now))
	var parts []string
	if len(gone) > 0 {
		parts = append(parts, "no longer there: "+some(gone))
	}
	if len(added) > 0 {
		parts = append(parts, "there now: "+some(added))
	}
	return strings.Join(parts, "; ")
}

// some lists up to three names.
func some(names []string) string {
	if len(names) > 3 {
		return strings.Join(names[:3], ", ") + fmt.Sprintf(" and %d more", len(names)-3)
	}
	return strings.Join(names, ", ")
}

// ignoredInReleases says which releases still hold ignored files. A release
// is never changed after the switch: the next push builds one without them.
func (a *App) ignoredInReleases(ctx context.Context, pl *planned, o CleanOptions, inScope func(string) bool, rep *RunReport) error {
	t := pl.sess.Target
	a.header("clean", pl.sess, "ignored files")
	defer a.emit(Idle{})
	c, err := a.connect(ctx, t, o.TrustHost)
	if err != nil {
		return a.fail(rep, Failure(err))
	}
	defer c.Close()
	a.emit(Busy{Text: "Reading the releases"})
	rs, err := liveRelease(ctx, c, t)
	if err != nil {
		a.emit(Idle{})
		return a.fail(rep, releaseErr(t, err))
	}
	a.emit(Idle{})
	a.targetCard(pl.sess, append(c.status(), releaseStatus(rs)...))
	a.emit(Busy{Text: "Reading the releases"})
	if err := pl.readMarker(ctx, c); err != nil {
		return a.fail(rep, Failure(err))
	}
	rep.MarkerChecked, rep.Marker, rep.Release = true, pl.marker, rs.Current
	files, err := pl.ignoredFiles(inScope)
	if err != nil {
		return a.fail(rep, Failure(err))
	}
	store := meta.Store{C: c, Root: t.MetaRoot()}
	var live []deploy.Item
	old, oldFiles := 0, 0
	for _, id := range rs.Releases {
		held, err := files.inRelease(ctx, c, store, pl, id)
		if err != nil {
			return a.fail(rep, Failure(err))
		}
		switch {
		case id == rs.Current:
			live = held
		case len(held) > 0:
			old++
			oldFiles += len(held)
		}
	}
	a.emit(Idle{})
	plan := Plan{Title: ignoredTitle, Meta: []string{"in git, ignored by " + t.Name}}
	rep.Deletes = live
	if len(live)+old == 0 {
		plan.Empty = "Nothing to remove: no release on " + t.Name + " holds a file from git that the target ignores."
		a.emit(PlanCard{Plan: plan})
		rep.Result = "nothing"
		return a.done(rep, nil)
	}
	var notes []Note
	if len(live) > 0 {
		plan.Meta = append(plan.Meta, "live release "+rs.Current, fmt.Sprintf("%d %s", len(live), plural(len(live), "file")))
		for _, it := range live {
			plan.Deletes = append(plan.Deletes, File{Path: it.Rel, Change: Removed, Size: it.Size, Off: true, Gone: it.Gone})
		}
		a.emit(PlanCard{Plan: plan})
		notes = append(notes, textNote("the next hoist push builds a release without them"))
	}
	if old > 0 {
		notes = append(notes, textNote(fmt.Sprintf("%d older %s still %s ignored files (%d %s), outside the web root and only used by hoist rollback; they go with keep_releases, or sooner with a lower keep_releases and hoist clean --prune",
			old, plural(old, "release"), plural(old, "holds", "hold"), oldFiles, plural(oldFiles, "file"))))
	}
	title := "Nothing was removed: " + t.Name + " deploys releases, and a release is not changed after it went live"
	if !o.DryRun && len(live) > 0 {
		a.emit(Message{Kind: MessageFail, Title: []string{title}, Notes: notes})
		rep.Result, rep.Error = "error", title
		return a.done(rep, Silent(ExitUsage))
	}
	a.emit(Message{Kind: MessageWarn, Title: []string{title}, Notes: notes})
	rep.Result = "nothing"
	if o.DryRun {
		rep.Result = "dry-run"
	}
	return a.done(rep, nil)
}

// inRelease lists the candidates release id holds: from its checksum list,
// or from the folder when it has none.
func (f *ignoredFiles) inRelease(ctx context.Context, c remote.Client, store meta.Store, pl *planned, id string) ([]deploy.Item, error) {
	sums, err := store.ReadReleaseSums(ctx, id)
	if errors.Is(err, fs.ErrNotExist) {
		copies, err := f.find(ctx, c, pl, meta.ReleasePath(store.Root, id))
		return copies.Found, err
	}
	if err != nil {
		return nil, err
	}
	var out []deploy.Item
	for _, it := range f.items {
		if _, ok := sums[it.Rel]; ok {
			out = append(out, it)
		}
	}
	slices.SortFunc(out, func(a, b deploy.Item) int { return strings.Compare(a.Rel, b.Rel) })
	return out, nil
}
