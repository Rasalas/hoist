package app

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"path"
	"slices"
	"strings"

	"github.com/rasalas/hoist/internal/deploy"
	"github.com/rasalas/hoist/internal/gitdiff"
	"github.com/rasalas/hoist/internal/meta"
	"github.com/rasalas/hoist/internal/remote"
	"github.com/rasalas/hoist/internal/ui/format"
)

// flow is the review, confirmation and run shared by push, rollback,
// restore, mark and edit once an op has been inspected.
type flow struct {
	a       *App
	command string // also what saved plans are stored under
	flag    string // a flag hints repeat after the command: " --ignored"
	o       *op
	rep     *RunReport
	verb    string // primary button: "Upload", "Roll back", "Restore"
	prep    string // "to" or "on" in the question
	armed   bool   // deletes take part
	whole   bool   // a release: every row is part of it, nothing to toggle
	force   bool   // drift does not block
	// allowRisky keeps risky uploads selected on LIVE (--allow-risky).
	allowRisky bool
	// allowMassDelete confirms unusually many deletes (--allow-mass-delete, ADR 047).
	allowMassDelete bool
	// allowConflicts uploads files with unresolved conflict markers (--allow-conflict-markers, ADR 058).
	allowConflicts bool
	pl             *planned // of a push
	// committed reports whether a path is uploaded from a commit, not from
	// the working tree; nil means never.
	committed func(rel string) bool
	yes       bool // confirmed by flag
	clean     bool // --clean
	showDiff  bool
	plan      Plan // title, meta and notes; files are filled in
	files     []File
	deletes   []File
	extra     int                               // changes that are not files (folders, the marker)
	done      string                            // what a run of only such changes did, for the result card
	ask       func(n, d int, size int64) string // overrides the question
	planOpts  *PlanOptions                      // what --plan records besides the files (restore)
	saved     func(*SavedPlan)                  // records more in a plan (releases)
	pull      *reviewPull                       // p in the review merges a drifted upload (push)
}

// prepare computes the rows of the plan.
func (f *flow) prepare() {
	f.files, f.deletes = nil, nil
	for _, it := range f.o.uploads() {
		v := f.o.planFile(it)
		v.Off = f.riskyOff(it)
		f.files = append(f.files, v)
	}
	for _, it := range f.o.deletes() {
		v := f.o.planFile(it)
		v.Off = !f.whole && ((!f.armed && it.CaseOf == "") || it.ByHand())
		f.deletes = append(f.deletes, v)
	}
	f.rep.Conflicts = conflictFiles(f.o.conflicts())
	f.rep.LineEndings = nil
	for _, it := range append(append([]deploy.Item{}, f.o.uploads()...), f.o.deletes()...) {
		if st := f.o.state(it); st.LineEndings != "" {
			f.rep.LineEndings = append(f.rep.LineEndings, it.Rel)
		}
	}
}

// lineEndingNote says which server copies have other line endings than
// expected; the run goes ahead (ADR 054).
func (f *flow) lineEndingNote() []Note {
	n := len(f.rep.LineEndings)
	if n == 0 {
		return nil
	}
	styles := map[string]bool{}
	tail := "; the upload replaces " + plural(n, "it", "them")
	for _, it := range append(append([]deploy.Item{}, f.o.uploads()...), f.o.deletes()...) {
		if s := f.o.state(it).LineEndings; s != "" {
			styles[s] = true
			if it.Op == deploy.Delete {
				tail = ""
			}
		}
	}
	names := strings.Join(f.rep.LineEndings[:min(n, 3)], ", ")
	if n > 3 {
		names += fmt.Sprintf(" and %d more", n-3)
	}
	return []Note{muted(fmt.Sprintf("%d server %s only in line endings (%s) and %s not count as changed: %s%s", n, plural(n, "copy differs", "copies differ"),
		strings.Join(slices.Sorted(maps.Keys(styles)), ", "), plural(n, "does", "do"), names, tail))}
}

// riskyOff reports whether a risky upload starts deselected: on LIVE, without --allow-risky.
func (f *flow) riskyOff(it deploy.Item) bool {
	return !f.whole && it.Risky != "" && f.o.sess.Target.IsLive() && !f.allowRisky
}

// card is the plan with the current rows.
func (f *flow) card() Plan {
	md := f.massDelete(nil)
	f.rep.MassDelete = nil
	if md.Over {
		f.rep.MassDelete = massReport(md, f.allowMassDelete)
	}
	p := f.cardOf(f.files, f.deletes, f.massNotes(md, false))
	if f.cleaning() {
		p.Meta = append(p.Meta, selected(f.deletes, false)...)
	} else {
		p.Summary = p.Summary || len(f.files)+len(f.deletes) > 0
	}
	return p
}

// reviewCard is the plan while a person selects in the review, and the
// record it leaves: counts and notes follow the selection.
func (f *flow) reviewCard(sel Selection) Plan {
	files, deletes := slices.Clone(f.files), slices.Clone(f.deletes)
	for i := range files {
		if row, ok := f.pull.file(i); ok {
			files[i] = row
		}
		files[i].Off = !sel.Files[i]
	}
	for i := range deletes {
		deletes[i].Off = !sel.Deletes[i]
	}
	p := f.cardOf(files, deletes, f.massNotes(f.massDelete(sel.Deletes), sel.AllowMassDelete))
	p.Summary = false
	switch {
	case f.cleaning() || len(files) == 0 && len(deletes) > 0:
		p.Meta = append(p.Meta, selected(deletes, true)...)
	case len(files) > 0:
		p.Meta = append(p.Meta, selected(files, true)...)
	}
	return p
}

// cardOf is the plan with rows, without the count of selected files.
func (f *flow) cardOf(files, deletes []File, mass []Note) Plan {
	p := f.plan
	if p.Title == "" {
		p.Title = "Plan"
	}
	p.Files, p.Deletes = files, deletes
	p.Meta = append([]string(nil), p.Meta...)
	if p.Release == nil {
		p.Release = f.o.tasks
	}
	how := "--allow-risky"
	if !f.yes {
		how = "r in the review or " + how
	}
	p.Notes = append(append(riskyNotes(files, f.o.sess.Target.IsLive(), how), mass...), p.Notes...)
	if f.o.agent {
		p.Notes = append(p.Notes, agentNotes(f.o.sess.Target)...)
	}
	p.Notes = append(p.Notes, f.lineEndingNote()...)
	if !f.whole && armable(deletes) > 0 && p.DeleteNote == "" {
		p.DeleteNote = "stays on the server unless deletes are armed (d, or --delete)"
	}
	return p
}

// selected counts the files that take part: "16 files", "1.2 KB", or "16 of
// 17 files" with of.
func selected(files []File, of bool) []string {
	n, size := 0, int64(0)
	for _, f := range files {
		if !f.Off {
			n, size = n+1, size+f.Size
		}
	}
	all := n
	if of {
		all = len(files)
	}
	return []string{ofAll(n, all, "file", "files"), format.Size(size)}
}

// ofAll is "16 of 17 files", or "17 files" for all of them.
func ofAll(n, all int, one, many string) string {
	if n == all {
		return fmt.Sprintf("%d %s", n, plural(n, one, many))
	}
	return fmt.Sprintf("%d of %d %s", n, all, plural(all, one, many))
}

func count(sel []bool) int {
	n := 0
	for _, on := range sel {
		if on {
			n++
		}
	}
	return n
}

// armable counts deletes that arming selects: off, and not only by hand.
func armable(files []File) int {
	n := 0
	for _, f := range files {
		if f.Off && !f.Overlay && !f.Gone {
			n++
		}
	}
	return n
}

func offCount(files []File) int {
	n := 0
	for _, f := range files {
		if f.Off {
			n++
		}
	}
	return n
}

func (f *flow) printPlan() { f.a.emit(PlanCard{Plan: f.card()}) }

func (f *flow) question(n, d int, size int64) string {
	if f.ask != nil {
		return f.ask(n, d, size)
	}
	return f.defaultQuestion(n, d)
}

// defaultQuestion is "Upload 2 files and delete 1 to NAME?".
func (f *flow) defaultQuestion(n, d int) string {
	q := fmt.Sprintf("%s %d %s", f.verb, n, plural(n, "file"))
	if d > 0 {
		q += fmt.Sprintf(" and delete %d", d)
	}
	return q + " " + f.prep + " " + f.o.sess.Target.Name + "?"
}

// selection applies a confirmed choice to the op's items.
func (f *flow) selection(files, deletes []bool) (ups, dels []deploy.Item) {
	for i, it := range f.o.uploads() {
		if (files == nil && !f.riskyOff(it)) || (files != nil && files[i]) {
			ups = append(ups, it)
		}
	}
	for i, it := range f.o.deletes() {
		if (deletes == nil && (f.armed || it.CaseOf != "") && !it.ByHand()) || (deletes != nil && deletes[i]) {
			dels = append(dels, it)
		}
	}
	return ups, dels
}

// request is what the flow asks the gate for, before anyone confirmed it.
func (f *flow) request(ups, dels []deploy.Item, clean bool) deploy.Request {
	return deploy.Request{Uploads: ups, Deletes: dels, Armed: f.armed, Force: f.force, Clean: clean, AllowRisky: f.allowRisky,
		AllowMassDelete: f.allowMassDelete, AllowConflicts: f.allowConflicts}
}

// review is what the Interactor shows to confirm the plan.
func (f *flow) review() Review {
	t := f.o.sess.Target
	r := Review{Verb: f.verb, Target: t.Name, Env: EnvLabel(t), Plan: f.card(), Armed: f.armed, Force: f.force, AllowConflicts: f.allowConflicts, WholeRelease: f.whole,
		Leftovers: len(f.o.prep.Leftovers()), Clean: f.clean, Ask: f.question, Extra: f.extra, Card: f.reviewCard,
		Diff: func(del bool, i int) string {
			if del {
				return f.o.itemDiff(f.o.deletes()[i])
			}
			if d, ok := f.pull.diff(i); ok {
				return d
			}
			return f.o.itemDiff(f.o.uploads()[i])
		}}
	if f.pull != nil {
		r.Pull = f.pull.row
	}
	if f.o.spec.DeleteLimit != nil && !f.allowMassDelete {
		r.MassDelete = func(sel []bool) string {
			if md := f.massDelete(sel); md.Over {
				return massTitle(md)
			}
			return ""
		}
	}
	return r
}

// confirm shows the plan and asks. It returns the approval to run.
func (f *flow) confirm(ctx context.Context) (deploy.Approval, error) {
	t := f.o.sess.Target
	f.prepare()
	f.a.emit(PlanCard{Plan: f.card(), Asks: !f.yes})
	f.rep.Leftovers = append(f.rep.Leftovers, f.o.prep.Leftovers()...)
	ups, dels := f.selection(nil, nil)
	pick := func(sel Selection) deploy.Request {
		if f.whole {
			sel.Files, sel.Deletes = nil, nil
		}
		ups, dels := f.selection(sel.Files, sel.Deletes)
		req := f.request(ups, dels, sel.Clean)
		req.Armed = true // the list shows deletes selected only once armed
		// Risky rows start off; the review selects one only through r or space on its row.
		req.AllowRisky = true
		req.AllowMassDelete = sel.AllowMassDelete || f.allowMassDelete
		return req
	}
	stop := f.a.held.keepAlive()
	a, err := Confirm(ctx, f.o.prep, f.request(ups, dels, f.clean), f.yes, f.a.Ask, f.review(), pick, f, f.question(len(ups), len(dels), 0))
	stop()
	if !errors.Is(err, ErrPullConflict) {
		f.pull.report()
	}
	switch {
	case errors.Is(err, ErrPullConflict) && f.pull != nil:
		return a, f.pull.conflict(f.rep)
	case errors.Is(err, ErrDeclined):
		return a, ErrCancelled
	case errors.Is(err, deploy.ErrUnconfirmed) || errors.Is(err, deploy.ErrYesOnLive):
		return a, f.a.refuseUnconfirmed(f.command+f.flag, t.IsLive(), f.yes)
	}
	return a, f.gateErr(err)
}

// check runs the gate's checks without a confirmation and reports drift.
func (f *flow) check(req deploy.Request) (deploy.Checked, error) {
	ch, err := f.o.prep.Check(req)
	if err != nil {
		return ch, f.gateErr(err)
	}
	f.Forced(ch.Forced)
	return ch, nil
}

// gateErr reports what the gate refused and maps it to an exit code.
func (f *flow) gateErr(err error) error {
	var de *deploy.DriftError
	if errors.As(err, &de) {
		return f.reportDrift(de.States)
	}
	var ce *deploy.ConflictError
	if errors.As(err, &ce) {
		return f.reportConflicts(ce)
	}
	var me *deploy.MassDeleteError
	if errors.As(err, &me) {
		return f.massRefused(me)
	}
	return err
}

// Forced notes drift that --force overrides (Reporter).
func (f *flow) Forced(drift []deploy.State) {
	if len(drift) == 0 {
		return
	}
	for _, st := range drift {
		f.rep.Drift = append(f.rep.Drift, Drift{st.Item.Rel, st.Drift})
	}
	what := "replacing"
	if f.cleaning() {
		what = "removing"
	}
	f.a.emit(Message{Kind: MessageWarn, Title: []string{fmt.Sprintf("--force: %s %d %s changed on the server", what, len(drift), plural(len(drift), "file"))},
		Notes: []Note{muted("the server copies are in " + f.o.relBackup())}})
}

// LeftoversKept notes temp files that stay on the server (Reporter).
func (f *flow) LeftoversKept(n int) {
	f.a.emit(Message{Kind: MessageWarn, Title: []string{fmt.Sprintf("%d temp %s from an interrupted run", n, plural(n, "file"))},
		Notes: []Note{muted("left in place; pass --clean or run hoist clean to remove them")}})
}

// reportDrift explains files that changed on the server; nothing runs (exit 3).
func (f *flow) reportDrift(drift []deploy.State) error {
	for _, st := range drift {
		f.rep.Drift = append(f.rep.Drift, Drift{st.Item.Rel, st.Drift})
	}
	f.rep.Result = "drift"
	var notes []Note
	for _, d := range drift {
		notes = append(notes, badNote(d.Item.Rel+"  "+d.Drift))
	}
	notes = append(notes, muted("nothing was changed; --show-diff shows the differences, --force overrides"))
	if f.cleaning() {
		notes = append(notes, muted("to leave a file there, deselect it in the review or name the other paths: hoist clean --ignored <path>"))
	}
	f.a.emit(Message{Kind: MessageFail, Title: []string{fmt.Sprintf("%d %s changed on the server", len(drift), plural(len(drift), "file"))}, Notes: notes})
	if f.showDiff {
		for _, d := range drift {
			if diff := f.o.diff(d); diff != "" {
				f.a.emit(Diff{Text: diff})
			}
		}
	}
	return Silent(ExitDrift)
}

// confirmable refuses before connecting when nobody can confirm the run.
func (a *App) confirmable(command string, live, yes, plan, asks bool) error {
	if plan || asks {
		return nil
	}
	kind := deploy.ConfirmNone
	if yes {
		kind = deploy.ConfirmYes
	}
	if deploy.CanConfirm(live, kind) == nil {
		return nil
	}
	return a.refuseUnconfirmed(command, live, yes)
}

// refuseUnconfirmed explains how to run without a terminal.
func (a *App) refuseUnconfirmed(command string, live, yes bool) error {
	if live {
		var lines []string
		if yes {
			lines = append(lines, "--yes only confirms staging and dev targets.")
		}
		lines = append(lines, "Save the plan and apply exactly that plan:", "  hoist "+command+" --plan", "  hoist "+command+" --apply <plan id>")
		a.emit(Fail{Text: fmt.Sprintf("refusing to run hoist %s on a LIVE target without a terminal to confirm on.", command), Lines: lines})
		return Silent(ExitUsage)
	}
	a.emit(Fail{Text: fmt.Sprintf("refusing to run hoist %s without confirmation.", command),
		Lines: []string{fmt.Sprintf("Re-run with --yes, or save the plan with hoist %s --plan and run hoist %s --apply <plan id>.", command, command)}})
	return Silent(ExitUsage)
}

// execute runs an approved selection with progress and reports the result.
func (f *flow) execute(ctx context.Context, appr deploy.Approval) error {
	o := f.o
	ups, dels := appr.Selection()
	for _, it := range appr.RiskyLeftOut() {
		f.rep.RiskyLeftOut = append(f.rep.RiskyLeftOut, it.Rel)
	}
	f.rep.MassDelete = nil
	if md := o.prep.MassDelete(dels); md.Over {
		f.rep.MassDelete = massReport(md, true)
	}
	start := RunStart{Items: append(append([]deploy.Item{}, ups...), dels...), Temp: o.sess.Target.TempFile()}
	if r := o.spec.Release; r != nil {
		start.Release = r.ID
		if r.SwitchTo != "" {
			start.Release = r.SwitchTo
		}
	}
	f.a.emit(start)
	// Builds and tasks run for minutes without touching the client; a shell
	// connection takes the renewals alongside them.
	stop := func() {}
	if _, ok := remote.AsShell(o.client); ok {
		stop = f.a.held.keepAlive()
	}
	out := o.execute(ctx, appr, func(e deploy.Event) { f.a.emit(RunStep{Event: e}) })
	stop()
	f.a.emit(RunEnd{})
	f.outcome(out)
	f.result(ctx, out)
	if f.command == "push" && out.State == deploy.Complete {
		f.a.probeMeta(ctx, o.sess.Target, out.Marker, f.rep)
	}
	code := exitCode(out, ctx.Err() != nil)
	if code == ExitOK {
		return f.finish(nil)
	}
	return f.finish(Silent(code))
}

// outcome records what a run did in the report.
func (f *flow) outcome(out deploy.Outcome) {
	r := f.rep
	r.Result = string(out.State)
	r.Files = out.Results
	r.Cleaned = append(r.Cleaned, out.Cleaned...)
	r.Leftovers = append(r.Leftovers, out.Left...)
	r.Warnings = append(r.Warnings, out.Warnings...)
	r.RestoreErrors = nil
	for _, e := range out.RestoreErrs {
		r.RestoreErrors = append(r.RestoreErrors, fmt.Sprint(e))
	}
	if out.Err != nil {
		r.Error = out.Err.Error()
	}
	r.IncludesWritten = out.Includes != nil
	if out.Release != "" {
		r.Release, r.PreviousRelease = out.Release, out.PreviousRelease
	}
	r.Tasks, r.Pruned, r.Steps = out.Tasks, out.Pruned, out.Steps
	r.RemovedDirs = nil
	for _, d := range out.RemovedDirs {
		r.RemovedDirs = append(r.RemovedDirs, f.o.relDir(d))
	}
	if out.Marker != nil && (out.State == deploy.Complete || out.State == deploy.TaskFailed) {
		r.MarkerWritten = true
		r.Written, _ = meta.ParseMarker(out.Marker)
	}
}

// opcacheNote follows runs that changed .php files.
const opcacheNote = "OPcache may run the old PHP code for a while (revalidate_freq)"

func uploadedPHP(rs []deploy.Result) bool {
	for _, r := range rs {
		if r.Item.Op == deploy.Upload && r.Status == deploy.Done && strings.EqualFold(path.Ext(r.Item.Rel), ".php") {
			return true
		}
	}
	return false
}

// result reports the card that ends a run.
func (f *flow) result(ctx context.Context, out deploy.Outcome) {
	o := f.o
	var ch *deploy.ChangedError
	if out.State == deploy.Unchanged && errors.As(out.Err, &ch) {
		f.changed(ch)
		return
	}
	var ce *deploy.ConflictError
	if out.State == deploy.Unchanged && errors.As(out.Err, &ce) {
		f.buildConflicts(ce)
		return
	}
	if o.spec.Release != nil {
		f.releaseResult(ctx, out)
		return
	}
	written := out.Marker
	sum := deploy.Summarize(out.Results)
	var counts []string
	if sum.Uploaded > 0 {
		counts = append(counts, fmt.Sprintf("%d uploaded (%s)", sum.Uploaded, format.Size(sum.Bytes)))
	}
	if sum.Deleted > 0 {
		counts = append(counts, fmt.Sprintf("%d deleted", sum.Deleted))
	}
	if n := len(out.RemovedDirs); n > 0 {
		counts = append(counts, fmt.Sprintf("%d empty %s removed", n, plural(n, "folder")))
	}
	if f.done != "" {
		counts = append(counts, f.done)
	}
	if len(counts) == 0 {
		counts = append(counts, "no files changed")
	}
	counts[len(counts)-1] += " in " + format.Duration(out.Took)
	notes := taskNotes(out.Tasks)
	_, netFailure := explainNet(out.Err) // runFailure names the file
	for _, r := range out.Results {
		if r.Status == deploy.Failed && !netFailure {
			notes = append(notes, badNote(fmt.Sprintf("%s %s: %v", r.Item.Op, r.Item.Rel, r.Err)))
		}
	}
	for _, p := range out.Cleaned {
		notes = append(notes, infoNote("removed leftover "+p))
	}
	for _, w := range out.Warnings {
		notes = append(notes, warnNote(w))
	}
	backup := muted("backup "+o.backupID(), "undo with hoist rollback "+o.backupID())
	switch out.State {
	case deploy.Complete:
		switch {
		case f.done != "" && len(out.Results) == 0: // the title already says it
		case written != nil && o.spec.Kind == deploy.KindRollback:
			notes = append(notes, okNote("deploy marker restored"))
		case written != nil:
			notes = append(notes, okNote(markerUpdated(written)))
		case o.spec.Kind == deploy.KindDeploy:
			notes = append(notes, muted("deploy marker not updated (partial deploy)"))
		case o.marked:
			notes = append(notes, okNote("deploy marker restored"))
		}
		// Removed folders are not recorded, so a folder-only rollback has nothing to undo.
		if len(out.Results) > 0 || o.marked || len(o.spec.Mkdirs) > 0 {
			notes = append(notes, backup)
		}
		if uploadedPHP(out.Results) {
			notes = append(notes, muted(opcacheNote))
		}
		f.a.emit(Message{Kind: MessageOK, Title: append([]string{"Done"}, counts...), Notes: notes})
	case deploy.Unchanged:
		title, why, hint := runFailure(out, "Failed: ")
		if ctx.Err() != nil {
			title, why, hint = "Stopped", nil, nil
		}
		notes = append(append(notes, why...), leftNotes(out.Left)...)
		f.a.emit(Message{Kind: MessageFail, Title: []string{title}, Notes: append(notes, hint...)})
	case deploy.Restored:
		title, why, hint := runFailure(out, "Failed during the swap: ")
		notes = append(notes, why...)
		notes = append(notes, muted(fmt.Sprintf("the %d %s already swapped %s restored from the backup; the live site is as before",
			sum.RolledBack, plural(sum.RolledBack, "file"), plural(sum.RolledBack, "was", "were"))))
		f.a.emit(Message{Kind: MessageFail, Title: []string{title}, Notes: append(notes, hint...)})
	case deploy.Inconsistent:
		title, why, hint := runFailure(out, "Server in a mixed state: ")
		if len(why) > 0 {
			title = "Server in a mixed state: " + lowerFirst(title)
		}
		notes = append(notes, why...)
		for _, e := range out.RestoreErrs {
			notes = append(notes, badNote("restore "+e.Error()))
		}
		notes = append(notes, textNote(fmt.Sprintf("live now: %d %s restored to the previous version, %d new or partly written (listed above)",
			sum.RolledBack, plural(sum.RolledBack, "file"), len(out.RestoreErrs))))
		notes = append(notes, textNote(fmt.Sprintf("the originals are in %s; fix the cause and run hoist rollback %s", o.relBackup(), o.backupID())))
		f.a.emit(Message{Kind: MessageFail, Title: []string{title}, Notes: append(notes, hint...)})
	case deploy.TaskFailed:
		notes = append(notes, textNote("fix the cause and push again, or undo with hoist rollback "+o.backupID()))
		f.a.emit(Message{Kind: MessageFail, Title: append([]string{"The files are live, but " + failedName(out.Tasks) + " failed"}, counts...), Notes: notes})
	case deploy.MarkerFailed:
		notes = append(notes, muted("the next --since remote uses the previous marker"), backup)
		f.a.emit(Message{Kind: MessageWarn, Title: []string{"All files are live, but the deploy marker was not written: " + errText(out.Err)}, Notes: notes})
	}
}

// changed reports a run the re-check stopped before the swap (ADR 046).
func (f *flow) changed(ch *deploy.ChangedError) {
	f.rep.Result = "drift"
	var notes []Note
	for _, c := range ch.Changes {
		f.rep.Drift = append(f.rep.Drift, Drift{c.Rel, c.What + " during the run"})
		notes = append(notes, badNote(c.Rel+"  "+c.What))
	}
	what := "temp files were removed"
	if f.o.spec.Release != nil {
		what = "the new release folder was removed"
	}
	notes = append(notes, muted("nothing on the server was changed; "+what))
	hint := "run hoist " + f.command + f.flag + " again to review the change"
	if f.command == "push" {
		hint += ", or hoist pull to merge it first"
	}
	notes = append(notes, textNote(hint))
	n := len(ch.Changes)
	f.a.emit(Message{Kind: MessageFail, Title: []string{fmt.Sprintf("Stopped before the swap: %d %s changed on the server since the check", n, plural(n, "file"))}, Notes: notes})
}

// markerUpdated names the commit and overlay a written marker records.
func markerUpdated(written []byte) string {
	m, err := meta.ParseMarker(written)
	if err != nil || len(m.Overlay) == 0 {
		return "deploy marker updated"
	}
	return "deploy marker updated: " + gitdiff.Short(m.Commit) + " + " + overlaySummary(m.Overlay)
}

// runFailure is the title of a failed run and, for a network failure, the
// likely cause and a hint; the raw error stays in --json.
func runFailure(out deploy.Outcome, prefix string) (title string, why, hint []Note) {
	p, ok := explainNet(out.Err)
	if !ok {
		return prefix + errText(out.Err), nil, nil
	}
	p.Read = false
	for _, r := range out.Results {
		if r.Status != deploy.Failed {
			continue
		}
		switch {
		case out.Stage == deploy.StageSwap:
			p.What = "renaming " + r.Item.Rel + " into place"
		case r.Item.Op == deploy.Delete:
			p.What = "deleting " + r.Item.Rel
		default:
			p.What = "uploading " + r.Item.Rel
		}
		break
	}
	return p.Title(), []Note{textNote(upper(p.Cause) + ".")}, []Note{muted(p.Hint)}
}

// leftNotes say that the live site is unchanged and which temp files of
// the run stay on the server.
func leftNotes(left []string) []Note {
	if len(left) == 0 {
		return []Note{muted("nothing on the server was changed; temp files were removed")}
	}
	notes := []Note{warnNote(fmt.Sprintf("the live site is unchanged; %d temp %s of this run could not be removed, hoist clean removes %s",
		len(left), plural(len(left), "file"), plural(len(left), "it", "them")))}
	for i, l := range left {
		if i == 10 {
			notes = append(notes, muted(fmt.Sprintf("and %d more", len(left)-10)))
			break
		}
		notes = append(notes, muted("  "+l))
	}
	return notes
}

func lowerFirst(s string) string {
	if s == "" || s[0] < 'A' || s[0] > 'Z' {
		return s
	}
	return string(s[0]-'A'+'a') + s[1:]
}

func errText(err error) string {
	if err == nil {
		return "unknown error"
	}
	return err.Error()
}

// finish emits the run's report and passes err through.
func (f *flow) finish(err error) error { return f.a.done(f.rep, err) }

// newRunReport starts the report of command.
func (a *App) newRunReport(command string, t *Session) *RunReport {
	r := &RunReport{}
	r.Command = command
	if t != nil {
		r.Target = t.Target
	}
	return r
}

// fail reports an error that happened before anything ran.
func (a *App) fail(r *RunReport, err error) error {
	r.Result = "error"
	r.Error = err.Error()
	return a.done(r, err)
}

// done completes the report with err's exit code and emits it.
func (a *App) done(r *RunReport, err error) error {
	r.ExitCode = ExitCode(err)
	if r.Result == "" && err != nil {
		r.Result = "error"
		if r.Error == "" {
			r.Error = err.Error()
		}
	}
	a.emit(Report{Doc: r})
	return err
}
