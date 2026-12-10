package cmd

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"strings"

	"github.com/rasalas/hoist/internal/deploy"
	"github.com/rasalas/hoist/internal/gitdiff"
	"github.com/rasalas/hoist/internal/meta"
	"github.com/rasalas/hoist/internal/remote"
	"github.com/rasalas/hoist/internal/term"
	"github.com/rasalas/hoist/internal/ui/view"
	"github.com/spf13/cobra"
)

type pushOptions struct {
	rng          rangeFlags
	delete       bool
	dryRun       bool
	yes          bool
	confirmHost  string
	trustHost    bool
	force        bool
	showDiff     bool
	clean        bool
	json         bool
	withIncludes bool
	fast         bool
	plan         bool
	apply        string
}

func newPushCmd(c *cli) *cobra.Command {
	o := &pushOptions{}
	cmd := &cobra.Command{
		Use:   "push [paths...]",
		Short: "Upload changed files to the target",
		Long: `Upload the files that changed since the base (see hoist status) to the target.

With paths and no --since, exactly those files or directories are uploaded.
With paths and --since, the changes are limited to those paths. --all uploads
every deployable file below the local root.

Before anything is uploaded, hoist downloads every server file the push would
overwrite or delete into .hoist/backups/ and compares it with the base. If a
file was changed on the server, or an added file already exists there, the
push stops (exit 3) unless --force is given.

The upload has two phases: all files go to temp names first, and only when
every upload succeeded are they renamed into place, followed by the deletes
and the deploy marker. hoist rollback undoes a push from its backup.

On a terminal hoist prints the plan and asks: enter uploads, esc cancels, and
the arrow keys open the file list to deselect files or arm deletes. Without a
terminal, staging and dev targets accept --yes; LIVE targets need a saved
plan: --plan prints and stores it with a plan id, --apply <id> runs exactly
that plan and refuses if anything changed since. Remote deletes only happen
when armed (d in the list, or --delete).

Files deployed through include patterns (vendor/, dist/) are not in git, so a
range push leaves them out. --with-includes (or include_with_ranges = true in
the target) compares them with the server and uploads the missing and changed
ones: sizes first, then the content of equal-sized files unless --fast. They
are backed up but never drift-checked. Without it, push mentions include files
whose size differs from the server.`,
		Example: `  hoist push
  hoist push --dry-run
  hoist push wp-content/themes/acme/style.css
  hoist push --since remote --delete
  hoist push --plan --json && hoist push --apply 3f9c2a1b
  hoist push -t staging --yes --json`,
		RunE: func(cmd *cobra.Command, args []string) error { return c.runPush(cmd, args, o) },
	}
	addPlanFlags(cmd, &o.rng)
	f := cmd.Flags()
	f.BoolVar(&o.delete, "delete", false, "also delete files on the server that were deleted or renamed in git")
	f.BoolVarP(&o.dryRun, "dry-run", "n", false, "show what would happen without connecting")
	f.BoolVarP(&o.yes, "yes", "y", false, "skip the confirmation for staging/dev targets")
	f.StringVar(&o.confirmHost, "confirm-host", "", "removed; use --plan and --apply")
	_ = f.MarkHidden("confirm-host")
	f.BoolVar(&o.trustHost, "trust-host-key", false, "accept and save an unknown SFTP host key")
	f.BoolVar(&o.force, "force", false, "upload even when files were changed on the server")
	f.BoolVar(&o.showDiff, "show-diff", false, "print a unified diff for files changed on the server")
	f.BoolVar(&o.clean, "clean", false, "remove temp files of interrupted runs found next to the uploads")
	f.BoolVar(&o.json, "json", false, "print the result as JSON (no prompts, no TUI)")
	f.BoolVar(&o.withIncludes, "with-includes", false, "also upload include-pattern files that differ from the server (range pushes)")
	f.BoolVar(&o.fast, "fast", false, "with --with-includes: compare include files by size only")
	addPlanApplyFlags(cmd, &o.plan, &o.apply)
	return cmd
}

// confirmHostRemoved answers the flag that hoist no longer has.
func confirmHostRemoved(command, value string) error {
	if value == "" {
		return nil
	}
	return usagef("--confirm-host was removed: hoist no longer asks for the host name.\n"+
		"On a terminal, confirm in the action row. Without one, save the plan and apply it:\n"+
		"  hoist %s --plan\n  hoist %s --apply <plan id>", command, command)
}

func (c *cli) runPush(cmd *cobra.Command, args []string, o *pushOptions) error {
	if err := confirmHostRemoved("push", o.confirmHost); err != nil {
		return err
	}
	if o.json {
		c.startJSON()
	}
	if o.apply != "" {
		return c.applyPush(cmd, args, o)
	}
	if o.plan && o.dryRun {
		return usagef("--plan connects and checks the server; it does not combine with --dry-run")
	}
	pl, err := c.newPlanned(o.rng, args)
	if err != nil {
		return err
	}
	pl.withIncludes, pl.fast = o.withIncludes, o.fast
	if o.dryRun {
		return c.dryRun(pl, o)
	}
	if err := c.confirmable("push", pl.sess.target.IsLive(), o.yes, o.plan); err != nil {
		return err
	}
	return c.pushRun(pl, o, nil)
}

func (c *cli) dryRun(pl *planned, o *pushOptions) error {
	if pl.rf.since == "remote" {
		return usagef("--dry-run never connects, so it cannot read the deploy marker; use hoist status --since remote")
	}
	if err := pl.build(); err != nil {
		return err
	}
	if c.jsonW != nil {
		c.emitJSON(jsonRun{jsonPlan: planJSON("push", pl), Result: "dry-run", Drift: []jsonDrift{}, Identical: []string{}, Files: []jsonOutcome{},
			Leftovers: []string{}, Cleaned: []string{}, Warnings: []string{}})
		return nil
	}
	scr := c.newScreen("push", projectMeta(pl.sess)+" "+term.T.Glyphs.Sep+" dry run")
	scr.print(scr.targetCard(pl.sess, offlineStatus(pl)))
	notes := planNotes(pl, nil)
	if withIncludes(pl) && pl.rng != nil && len(pl.sess.target.Include) > 0 {
		notes = append(notes, view.Muted("include files are compared with the server only when hoist connects; the dry run leaves them out"))
	}
	scr.print(offlineCard(pl, o.delete, notes))
	fmt.Fprintln(term.W, term.T.Styles.Muted.Render("Dry run: nothing was uploaded or deleted."))
	return nil
}

// withIncludes reports whether a range push also deploys include files.
func withIncludes(pl *planned) bool {
	return pl.withIncludes || pl.sess.target.IncludeWithRanges
}

// pushOp prepares a push: read the marker, plan, inspect.
func pushOp(ctx context.Context, pl *planned, c remote.Client, progress func(done, total int)) (*op, error) {
	if err := pl.readMarker(ctx, c); err != nil {
		return nil, failure(err)
	}
	if err := pl.build(); err != nil {
		return nil, err
	}
	if err := pl.checkIncludes(ctx, c, withIncludes(pl), pl.fast); err != nil {
		return nil, failure(err)
	}
	o := newOp(pl.sess, c, deploy.KindDeploy)
	o.spec.Uploads = append(append([]deploy.Item{}, pl.plan.Uploads...), pl.includes...)
	o.spec.Deletes = pl.plan.Deletes
	o.spec.PrevMarker = pl.markerRaw
	if pl.rng != nil || pl.mode == modeAll {
		o.spec.Commit = pl.head()
	}
	o.spec.BaseCommit = pl.baseCommit()
	o.baseLabel = "base " + gitdiff.Short(o.spec.BaseCommit)
	var blobs *gitdiff.Blobs
	if pl.repo != nil && o.spec.BaseCommit != "" {
		b, err := pl.repo.OpenBlobs()
		if err != nil {
			return nil, failure(err)
		}
		blobs = b
		defer blobs.Close()
	}
	o.spec.Base, o.baseNote = pl.baseFunc(blobs)
	o.spec.Marker = func(in deploy.MarkerInput) ([]byte, bool) {
		if !pl.complete(fromGit(in.Uploads) + fromGit(in.Identical)) {
			return nil, false
		}
		m, _ := pl.newMarker(in.BackupID)
		return m, false
	}
	if pl.empty() {
		return o, nil
	}
	if err := o.inspect(ctx, progress); err != nil {
		return nil, failure(err)
	}
	pl.includes = nil
	for _, it := range o.uploads() {
		if it.Include {
			pl.includes = append(pl.includes, it)
		}
	}
	return o, nil
}

// checkProgress is the spinner text while Inspect backs up server files.
func (s *screen) checkProgress(done, total int) {
	s.spin(fmt.Sprintf("Backing up and checking server files  %d of %d", done, total))
}

// pushRun connects, shows the plan and uploads. With a saved plan (apply)
// it runs that plan without asking.
func (c *cli) pushRun(pl *planned, po *pushOptions, saved *savedPlan) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	t := pl.sess.target
	rep := c.newRunReport("push", pl)
	scr := c.newScreen("push", projectMeta(pl.sess))
	defer scr.stop()
	client, conn, err := scr.connect(ctx, t, po.trustHost)
	if err != nil {
		return rep.fail(failure(err))
	}
	defer client.Close()
	scr.spin("Reading the deploy marker")
	o, err := pushOp(ctx, pl, client, scr.checkProgress)
	scr.stop()
	scr.print(scr.targetCard(pl.sess, append(connStatus(client, conn), markerPart(pl.marker, pl.markerRead)...)))
	if saved != nil && pl.markerRead && deploy.MarkerSum(pl.markerRaw) != saved.Marker {
		// A new marker moves the base, so check it before the plan is compared.
		return saved.drifted(&flow{scr: scr, rep: rep}, "the deploy marker changed")
	}
	if err != nil {
		return rep.fail(err)
	}
	rep.refresh(pl)
	f := &flow{scr: scr, o: o, rep: rep, verb: "Upload", prep: "to", armed: po.delete, force: po.force,
		yes: po.yes && !t.IsLive(), clean: po.clean, showDiff: po.showDiff,
		plan: view.Plan{Title: "Plan", Meta: rangeMeta(pl), Notes: planNotes(pl, o)}}
	if saved != nil && pl.empty() {
		return rep.done(saved.stale("there is nothing to upload any more"))
	}
	if pl.empty() {
		f.plan.Empty = "Nothing to hoist: no changes in " + rangeLabel(pl) + "."
		f.scr.print(view.PlanCard(term.T, f.card(), term.Width))
		rep.Result = "nothing"
		return rep.done(nil)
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
		f.scr.print(view.PlanCard(term.T, f.card(), term.Width))
		rep.Result = "nothing"
		return rep.done(nil)
	}
	if po.plan {
		return savePlanFor(f, "push", pl)
	}
	a, err := f.confirm("push")
	if err != nil {
		return rep.done(err)
	}
	if ups, dels := a.Selection(); len(ups)+len(dels) == 0 {
		scr.print(term.T.Styles.Muted.Render("Nothing selected; nothing changed. Pass --delete to delete the files listed above."))
		rep.Result = "nothing"
		return rep.done(nil)
	}
	return f.execute(ctx, a)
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
	if pl.rf.uncommitted {
		what = "working tree"
	}
	return []string{gitdiff.Short(r.Base) + ".." + what, fmt.Sprintf("%d %s", r.Commits, plural(r.Commits, "commit"))}
}

// planNotes are the lines below the plan rows.
func planNotes(pl *planned, o *op) []view.Part {
	th := term.T
	var notes []view.Part
	if o != nil && o.prep != nil {
		if n := len(o.identical()); n > 0 {
			notes = append(notes, view.Muted(fmt.Sprintf("%d %s already identical on the server and not listed", n, plural(n, "file is", "files are"))))
		}
	}
	if o != nil && o.baseNote != "" {
		notes = append(notes, view.Warn(th, o.baseNote))
	}
	if n := len(pl.dirty); n > 0 {
		notes = append(notes, view.Muted(fmt.Sprintf("%d uncommitted %s not in this plan (--uncommitted includes them)", n, plural(n, "file"))))
	}
	if pl.dirtyPlanned > 0 {
		notes = append(notes, view.Muted(fmt.Sprintf("%d planned %s uncommitted edits; the working-tree version is uploaded", pl.dirtyPlanned, plural(pl.dirtyPlanned, "file has", "files have"))))
	}
	if pl.includeChanges > 0 && !withIncludes(pl) {
		notes = append(notes, view.Note(th, includeHint(pl)))
	}
	sk := pl.plan.Skipped
	for i, s := range sk {
		if i == 5 {
			notes = append(notes, view.Muted(fmt.Sprintf("and %d more skipped", len(sk)-5)))
			break
		}
		notes = append(notes, view.Muted("skipped "+s.Path+" ("+s.Reason+")"))
	}
	return notes
}

// offlineStatus is the target card's status line without a connection.
func offlineStatus(pl *planned) []view.Part {
	parts := []view.Part{view.Muted("auth: " + authLabel(pl.sess.target))}
	switch {
	case pl.marker != nil || pl.markerRead:
		parts = append(parts, markerPart(pl.marker, pl.markerRead)...)
	case pl.mode == modeMergeBase:
		parts = append(parts, view.Muted("deploy marker not read (offline)"))
	}
	return parts
}

// offlineCard is the plan as git sees it: line counts against the base commit.
func offlineCard(pl *planned, armed bool, notes []view.Part) string {
	p := view.Plan{Title: "Plan", Meta: rangeMeta(pl), Notes: notes}
	var blobs *gitdiff.Blobs
	if pl.repo != nil && pl.baseCommit() != "" {
		if b, err := pl.repo.OpenBlobs(); err == nil {
			blobs = b
			defer blobs.Close()
		}
	}
	base, _ := pl.baseFunc(blobs)
	for _, it := range pl.plan.Uploads {
		f := view.File{Path: it.Rel, Size: it.Size, Include: it.Include, Sym: view.Modified}
		switch it.Kind {
		case gitdiff.Added:
			f.Sym = view.Added
		case gitdiff.Renamed:
			f.Sym, f.OldPath = view.Renamed, it.OldRel
		}
		if !it.Include && it.Size <= maxCountSize {
			if local, err := os.ReadFile(it.Local); err == nil {
				e, _ := base(it)
				f.Add, f.Del, f.Lines = gitdiff.Count(e.Content, local)
			}
		}
		p.Files = append(p.Files, f)
	}
	for _, it := range pl.plan.Deletes {
		f := view.File{Path: it.Rel, Sym: view.Removed, Off: !armed}
		if e, err := base(it); err == nil && e.Content != nil {
			_, f.Del, f.Lines = gitdiff.Count(e.Content, nil)
			f.Size = e.Size
		}
		p.Deletes = append(p.Deletes, f)
	}
	p.Meta = append(p.Meta, view.Summary(term.T, p.Files))
	if len(p.Deletes) > 0 && !armed {
		p.DeleteNote = "stays on the server unless deletes are armed (--delete)"
	}
	if pl.plan.Empty() {
		p.Empty = "Nothing to hoist: no changes in " + rangeLabel(pl) + "."
	}
	return view.PlanCard(term.T, p, term.Width)
}

func relBackup(o *op) string {
	return strings.TrimPrefix(o.backupDir(), o.sess.project.Root+string(os.PathSeparator))
}

// runReport collects the --json result of push and rollback.
type runReport struct {
	jsonRun
	c *cli
}

func (c *cli) newRunReport(command string, pl *planned) *runReport {
	r := &runReport{c: c, jsonRun: jsonRun{Drift: []jsonDrift{}, Identical: []string{}, Files: []jsonOutcome{}, Leftovers: []string{}, Cleaned: []string{}, Warnings: []string{}}}
	r.Command = command
	if pl != nil {
		r.jsonPlan = planJSON(command, pl)
	}
	return r
}

func (r *runReport) refresh(pl *planned) {
	cmd := r.Command
	r.jsonPlan = planJSON(cmd, pl)
}

func (r *runReport) outcome(out deploy.Outcome, written []byte) {
	r.Result = string(out.State)
	r.Files = outcomeJSON(out.Results)
	r.Cleaned = append(r.Cleaned, out.Cleaned...)
	r.Warnings = append(r.Warnings, out.Warnings...)
	r.RestoreErr = sprintErrs(out.RestoreErrs)
	if out.Err != nil {
		r.Error = out.Err.Error()
	}
	if written != nil && out.State == deploy.Complete {
		r.MarkerSet = true
		r.Written, _ = meta.ParseMarker(written)
	}
}

// fail reports an error that happened before anything ran.
func (r *runReport) fail(err error) error {
	r.Result = "error"
	r.Error = err.Error()
	return r.done(err)
}

// done prints the JSON document (in --json mode) and passes err through.
func (r *runReport) done(err error) error {
	if r.c.jsonW == nil {
		return err
	}
	r.ExitCode = exitCodeOf(err)
	if r.Result == "" && err != nil {
		r.Result = "error"
		if r.Error == "" {
			r.Error = err.Error()
		}
	}
	r.c.emitJSON(r.jsonRun)
	return err
}
