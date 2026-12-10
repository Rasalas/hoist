package cmd

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/rasalas/hoist/internal/deploy"
	"github.com/rasalas/hoist/internal/gitdiff"
	"github.com/rasalas/hoist/internal/term"
	"github.com/rasalas/hoist/internal/ui/format"
	"github.com/rasalas/hoist/internal/ui/tui"
	"github.com/rasalas/hoist/internal/ui/view"
)

// flow is the review, confirmation and run shared by push, rollback,
// restore and edit once an op has been inspected.
type flow struct {
	scr      *screen
	o        *op
	rep      *runReport
	verb     string // primary button: "Upload", "Roll back", "Restore"
	prep     string // "to" or "on" in the question
	armed    bool   // deletes take part
	force    bool   // drift does not block
	yes      bool   // confirmed by flag
	clean    bool   // --clean
	showDiff bool
	plan     view.Plan // title, meta and notes; files are filled in
	files    []view.File
	deletes  []view.File
	extra    int                               // changes that are not files (folders, the marker)
	done     string                            // what a run of only such changes did, for the result card
	ask      func(n, d int, size int64) string // overrides the question
	planOpts *planOptions                      // what --plan records besides the files (restore)
}

// maxCountSize keeps line counting away from large files.
const maxCountSize = 4 << 20

// state is what Inspect found for an item (nothing before an inspection).
func (o *op) state(it deploy.Item) deploy.State {
	if o.prep == nil {
		return deploy.State{}
	}
	return o.prep.State(it)
}

// serverCopy reads the backed-up server version of an item (nil when absent).
func (o *op) serverCopy(it deploy.Item) ([]byte, bool) {
	st := o.state(it)
	if !st.Exists || st.Saved == "" {
		return nil, false
	}
	b, err := os.ReadFile(filepath.Join(o.backupDir(), filepath.FromSlash(st.Saved)))
	return b, err == nil
}

// viewFile describes what an item changes on the server.
func (o *op) viewFile(it deploy.Item) view.File {
	f := view.File{Path: it.Rel, Size: it.Size, Include: it.Include}
	st := o.state(it)
	f.Drift = st.Drift
	if it.Op == deploy.Delete {
		f.Sym = view.Removed
		f.Size = st.Size
		if st.Size <= maxCountSize {
			if server, ok := o.serverCopy(it); ok {
				_, f.Del, f.Lines = gitdiff.Count(server, nil)
			}
		}
		return f
	}
	switch {
	case it.Kind == gitdiff.Renamed && it.OldRel != "":
		f.Sym, f.OldPath = view.Renamed, it.OldRel
	case !st.Exists:
		f.Sym = view.Added
	default:
		f.Sym = view.Modified
	}
	if it.Include || it.Size > maxCountSize || st.Size > maxCountSize {
		return f
	}
	local, err := os.ReadFile(it.Local)
	if err != nil {
		return f
	}
	server, _ := o.serverCopy(it)
	f.Add, f.Del, f.Lines = gitdiff.Count(server, local)
	return f
}

// itemDiff is the unified diff of what an item changes on the server.
func (o *op) itemDiff(it deploy.Item) string {
	if it.Include || it.Size > maxCountSize {
		return ""
	}
	server, _ := o.serverCopy(it)
	var local []byte
	if it.Op == deploy.Upload {
		b, err := os.ReadFile(it.Local)
		if err != nil {
			return err.Error()
		}
		local = b
	}
	if _, _, text := gitdiff.Count(server, local); !text {
		return ""
	}
	d, err := gitdiff.UnifiedDiff(it.Rel+" (server)", server, it.Rel+" (new)", local)
	if err != nil {
		return err.Error()
	}
	return d
}

// prepare computes the rows of the plan.
func (f *flow) prepare() {
	f.files, f.deletes = nil, nil
	for _, it := range f.o.uploads() {
		f.files = append(f.files, f.o.viewFile(it))
	}
	for _, it := range f.o.deletes() {
		v := f.o.viewFile(it)
		v.Off = !f.armed
		f.deletes = append(f.deletes, v)
	}
}

// card renders the plan with the given selection.
func (f *flow) card() view.Plan {
	p := f.plan
	if p.Title == "" {
		p.Title = "Plan"
	}
	p.Files, p.Deletes = f.files, f.deletes
	p.Meta = append([]string(nil), p.Meta...)
	if len(f.files)+len(f.deletes) > 0 {
		p.Meta = append(p.Meta, view.Summary(term.T, f.files))
	}
	if len(f.deletes) > 0 && !f.armed && p.DeleteNote == "" {
		p.DeleteNote = "stays on the server unless deletes are armed (d, or --delete)"
	}
	return p
}

func (f *flow) question(n, d int, size int64) string {
	if f.ask != nil {
		return f.ask(n, d, size)
	}
	q := fmt.Sprintf("%s %d %s", f.verb, n, plural(n, "file"))
	if d > 0 {
		q += fmt.Sprintf(" and delete %d", d)
	}
	return q + " " + f.prep + " " + f.o.sess.target.Name + "?"
}

// selection applies a confirmed choice to the op's items.
func (f *flow) selection(files, deletes []bool) (ups, dels []deploy.Item) {
	for i, it := range f.o.uploads() {
		if files == nil || files[i] {
			ups = append(ups, it)
		}
	}
	for i, it := range f.o.deletes() {
		if (deletes == nil && f.armed) || (deletes != nil && deletes[i]) {
			dels = append(dels, it)
		}
	}
	return ups, dels
}

// request is what the flow asks the gate for, before anyone confirmed it.
func (f *flow) request(ups, dels []deploy.Item, clean bool) deploy.Request {
	return deploy.Request{Uploads: ups, Deletes: dels, Armed: f.armed, Force: f.force, Clean: clean}
}

// confirm shows the plan and asks. It returns the approval to run.
func (f *flow) confirm(command string) (deploy.Approval, error) {
	c, t := f.scr.c, f.o.sess.target
	f.prepare()
	f.scr.print(view.PlanCard(term.T, f.card(), term.Width))
	leftovers := len(f.o.prep.Leftovers())
	f.rep.Leftovers = append(f.rep.Leftovers, f.o.prep.Leftovers()...)
	if c.ui.interactive && !f.yes && c.jsonW == nil {
		res, err := tui.RunReview(tui.ReviewInput{Theme: term.T, Verb: f.verb, Target: t.Name, Env: envLabel(t), Plan: f.card(),
			Armed: f.armed, Force: f.force, Leftovers: leftovers, Clean: f.clean, Ask: f.question, Extra: f.extra,
			Diff: func(del bool, i int) string {
				if del {
					return f.o.itemDiff(f.o.deletes()[i])
				}
				return f.o.itemDiff(f.o.uploads()[i])
			}}, term.Width, term.Height())
		fmt.Fprintln(term.W)
		if err != nil {
			return deploy.Approval{}, err
		}
		ups, dels := f.selection(res.Files, res.Deletes)
		req := f.request(ups, dels, res.Clean)
		req.Armed, req.Confirm = true, deploy.ConfirmInteractive // the list shows deletes selected only once armed
		a, err := deploy.Authorize(f.o.prep, req)
		return a, f.gateErr(err)
	}
	ups, dels := f.selection(nil, nil)
	req := f.request(ups, dels, f.clean)
	if _, err := f.check(req); err != nil {
		return deploy.Approval{}, err
	}
	if leftovers > 0 && !f.clean {
		f.scr.notice(fmt.Sprintf("%d temp %s from an interrupted run", leftovers, plural(leftovers, "file")),
			view.Muted("left in place; pass --clean or run hoist clean to remove them"))
	}
	switch {
	case f.yes:
		req.Confirm = deploy.ConfirmYes
	case c.ui.stdinTTY && c.jsonW == nil:
		ok, err := c.rt.YesNo(f.question(len(ups), len(dels), 0), false)
		if err != nil {
			return deploy.Approval{}, err
		}
		if !ok {
			return deploy.Approval{}, tui.ErrCancelled
		}
		req.Confirm = deploy.ConfirmInteractive
	}
	a, err := deploy.Authorize(f.o.prep, req)
	if errors.Is(err, deploy.ErrUnconfirmed) || errors.Is(err, deploy.ErrYesOnLive) {
		return deploy.Approval{}, refuseUnconfirmed(command, t.IsLive(), f.yes)
	}
	return a, f.gateErr(err)
}

// check runs the gate's checks without a confirmation and reports drift.
func (f *flow) check(req deploy.Request) (deploy.Checked, error) {
	ch, err := f.o.prep.Check(req)
	if err != nil {
		return ch, f.gateErr(err)
	}
	f.forced(ch.Forced)
	return ch, nil
}

// authorize asks the gate and reports what it refuses.
func (f *flow) authorize(req deploy.Request) (deploy.Approval, error) {
	a, err := deploy.Authorize(f.o.prep, req)
	if err != nil {
		return a, f.gateErr(err)
	}
	f.forced(a.Forced())
	return a, nil
}

// gateErr prints what the gate refused and maps it to an exit code.
func (f *flow) gateErr(err error) error {
	var de *deploy.DriftError
	if errors.As(err, &de) {
		return f.reportDrift(de.States)
	}
	return err
}

// confirmable refuses before connecting when nobody can confirm the run.
func (c *cli) confirmable(command string, live, yes, plan bool) error {
	if plan || c.ui.interactive || c.ui.stdinTTY {
		return nil
	}
	kind := deploy.ConfirmNone
	if yes {
		kind = deploy.ConfirmYes
	}
	if deploy.CanConfirm(live, kind) == nil {
		return nil
	}
	return refuseUnconfirmed(command, live, yes)
}

// forced notes drift that --force overrides.
func (f *flow) forced(drift []deploy.State) {
	if len(drift) == 0 {
		return
	}
	for _, st := range drift {
		f.rep.Drift = append(f.rep.Drift, jsonDrift{st.Item.Rel, st.Drift})
	}
	f.scr.notice(fmt.Sprintf("--force: replacing %d %s changed on the server", len(drift), plural(len(drift), "file")),
		view.Muted("the server copies are in "+relBackup(f.o)))
}

// reportDrift explains files that changed on the server; nothing runs (exit 3).
func (f *flow) reportDrift(drift []deploy.State) error {
	for _, st := range drift {
		f.rep.Drift = append(f.rep.Drift, jsonDrift{st.Item.Rel, st.Drift})
	}
	f.rep.Result = "drift"
	var parts []view.Part
	for _, d := range drift {
		parts = append(parts, view.Bad(term.T, d.Item.Rel+"  "+d.Drift))
	}
	parts = append(parts, view.Muted("nothing was changed; --show-diff shows the differences, --force overrides"))
	f.scr.message(false, fmt.Sprintf("%d %s changed on the server", len(drift), plural(len(drift), "file")), parts...)
	if f.showDiff && !f.scr.quiet {
		for _, d := range drift {
			if diff := f.o.diff(d); diff != "" {
				for _, l := range view.DiffLines(term.T, diff, term.Width, 0) {
					fmt.Fprintln(term.W, l)
				}
				fmt.Fprintln(term.W)
			}
		}
	}
	return silentExit(exitDrift)
}

// refuseUnconfirmed explains how to run without a terminal.
func refuseUnconfirmed(command string, live, yes bool) error {
	if live {
		term.Fail(fmt.Sprintf("refusing to run hoist %s on a LIVE target without a terminal to confirm on.", command))
		if yes {
			fmt.Fprintln(term.E, "--yes only confirms staging and dev targets.")
		}
		fmt.Fprintf(term.E, "Save the plan and apply exactly that plan:\n  hoist %s --plan\n  hoist %s --apply <plan id>\n", command, command)
		return silentExit(exitUsage)
	}
	term.Fail(fmt.Sprintf("refusing to run hoist %s without confirmation.", command))
	fmt.Fprintf(term.E, "Re-run with --yes, or save the plan with hoist %s --plan and run hoist %s --apply <plan id>.\n", command, command)
	return silentExit(exitUsage)
}

// execute runs an approved selection with live progress and prints the result card.
func (f *flow) execute(ctx context.Context, a deploy.Approval) error {
	o, scr := f.o, f.scr
	t := o.sess.target
	ups, dels := a.Selection()
	items := append(append([]deploy.Item{}, ups...), dels...)
	var on func(deploy.Event)
	var live *tui.Live
	switch {
	case scr.quiet:
		on = func(deploy.Event) {}
	case scr.anim:
		live = tui.StartLive(term.W, term.T, term.Width)
		defer live.Stop()
		on = tui.NewProgress(term.T, live, term.Width, items, t.TempFile()).Event
	default:
		on = plainEvents(len(items), t.TempFile())
	}
	out := o.execute(ctx, a, on)
	written := out.Marker
	if live != nil {
		live.Stop()
	}
	f.rep.outcome(out, written)
	if !scr.quiet {
		if !scr.anim {
			fmt.Fprintln(term.W)
		}
		f.result(ctx, out, written)
	}
	code := exitCode(out, ctx.Err() != nil)
	if code == exitOK {
		return f.rep.done(nil)
	}
	return f.rep.done(silentExit(code))
}

// plainEvents prints one line per finished item for logs and pipes.
func plainEvents(n int, temp bool) func(deploy.Event) {
	th := term.T
	stage := deploy.Stage(-1)
	return func(e deploy.Event) {
		if e.Stage != stage && (e.Index < 0 || e.Status != deploy.Running) {
			stage = e.Stage
			fmt.Fprintln(term.W, th.Styles.Muted.Render(tui.StageTitle(e.Stage, temp)))
		}
		if e.Index < 0 {
			return
		}
		prefix := th.Styles.Muted.Render(fmt.Sprintf("[%d/%d]", e.Index+1, n))
		switch e.Status {
		case deploy.Staged, deploy.Done:
			if e.Status == deploy.Staged || e.Stage != deploy.StageSwap || !temp {
				fmt.Fprintf(term.W, "  %s %s %s %s\n", prefix, th.Styles.OK.Render(th.Glyphs.OK), e.Item.Op, e.Item.Rel)
			}
		case deploy.Failed:
			fmt.Fprintf(term.W, "  %s %s %s %s: %v\n", prefix, th.Styles.Fail.Render(th.Glyphs.Fail), e.Item.Op, e.Item.Rel, e.Err)
		case deploy.RolledBack:
			fmt.Fprintf(term.W, "  %s %s %s restored from the backup\n", prefix, th.Styles.Warn.Render(th.Glyphs.Warn), e.Item.Rel)
		}
	}
}

// result prints the card that ends a run.
func (f *flow) result(ctx context.Context, out deploy.Outcome, written []byte) {
	o, scr, th := f.o, f.scr, term.T
	sum := deploy.Summarize(out.Results)
	var counts []string
	if sum.Uploaded > 0 {
		counts = append(counts, fmt.Sprintf("%d uploaded (%s)", sum.Uploaded, format.Size(sum.Bytes)))
	}
	if sum.Deleted > 0 {
		counts = append(counts, fmt.Sprintf("%d deleted", sum.Deleted))
	}
	if f.done != "" {
		counts = append(counts, f.done)
	}
	if len(counts) == 0 {
		counts = append(counts, "no files changed")
	}
	what := joinSep(counts) + " in " + format.Duration(out.Took)
	var parts []view.Part
	for _, r := range out.Results {
		if r.Status == deploy.Failed {
			parts = append(parts, view.Bad(th, fmt.Sprintf("%s %s: %v", r.Item.Op, r.Item.Rel, r.Err)))
		}
	}
	for _, p := range out.Cleaned {
		parts = append(parts, view.Note(th, "removed leftover "+p))
	}
	for _, w := range out.Warnings {
		parts = append(parts, view.Warn(th, w))
	}
	backup := view.Muted(fmt.Sprintf("backup %s %s undo with hoist rollback %s", o.backupID(), th.Glyphs.Sep, o.backupID()))
	switch out.State {
	case deploy.Complete:
		switch {
		case f.done != "" && len(out.Results) == 0: // the title already says it
		case written != nil && o.spec.Kind == deploy.KindRollback:
			parts = append(parts, view.OK(th, "deploy marker restored"))
		case written != nil:
			parts = append(parts, view.OK(th, "deploy marker updated"))
		case o.spec.Kind == deploy.KindDeploy:
			parts = append(parts, view.Muted("deploy marker not updated (partial deploy)"))
		case o.marked:
			parts = append(parts, view.OK(th, "deploy marker restored"))
		}
		// Removed folders are not recorded, so a folder-only rollback has nothing to undo.
		if len(out.Results) > 0 || o.marked || len(o.spec.Mkdirs) > 0 {
			parts = append(parts, backup)
		}
		scr.message(true, "Done "+th.Glyphs.Sep+" "+what, parts...)
	case deploy.Unchanged:
		title := "Failed: " + errText(out.Err)
		if ctx.Err() != nil {
			title = "Stopped"
		}
		parts = append(parts, view.Muted("nothing on the server was changed; temp files were removed"))
		scr.message(false, title, parts...)
	case deploy.Restored:
		parts = append(parts, view.Muted(fmt.Sprintf("the %d %s already swapped were restored from the backup; the server is as before", sum.RolledBack, plural(sum.RolledBack, "file"))))
		scr.message(false, "Failed during the swap: "+errText(out.Err), parts...)
	case deploy.Inconsistent:
		for _, e := range out.RestoreErrs {
			parts = append(parts, view.Bad(th, "restore "+e.Error()))
		}
		parts = append(parts, view.Text(fmt.Sprintf("the originals are in %s; fix the cause and run hoist rollback %s", relBackup(o), o.backupID())))
		scr.message(false, "Server in a mixed state: "+errText(out.Err), parts...)
	case deploy.MarkerFailed:
		parts = append(parts, view.Muted("the next --since remote uses the previous marker"), backup)
		scr.notice("All files are live, but the deploy marker was not written: "+errText(out.Err), parts...)
	}
}

func errText(err error) string {
	if err == nil {
		return "unknown error"
	}
	return err.Error()
}

func joinSep(parts []string) string {
	s := ""
	for i, p := range parts {
		if i > 0 {
			s += " " + term.T.Glyphs.Sep + " "
		}
		s += p
	}
	return s
}
