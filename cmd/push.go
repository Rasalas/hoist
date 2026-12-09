package cmd

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"strings"
	"time"

	"github.com/rasalas/hoist/internal/deploy"
	"github.com/rasalas/hoist/internal/gitdiff"
	"github.com/rasalas/hoist/internal/remote"
	"github.com/rasalas/hoist/internal/term"
	"github.com/rasalas/hoist/internal/ui/format"
	"github.com/rasalas/hoist/internal/ui/prompt"
	"github.com/spf13/cobra"
)

var pushFlags struct {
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
}

var pushCmd = &cobra.Command{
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

Targets are LIVE unless marked env = "staging" or "dev": LIVE targets need the
host name typed (or --confirm-host HOST); others accept --yes. Remote deletes
only happen with --delete.

Files deployed through include patterns (vendor/, dist/) are not in git, so a
range push leaves them out. --with-includes (or include_with_ranges = true in
the target) compares them with the server and uploads the missing and changed
ones: sizes first, then the content of equal-sized files unless --fast. They
are backed up but never drift-checked. Without it, push mentions include files
whose size differs from the server.`,
	Example: `  hoist push
  hoist push --dry-run
  hoist push wp-content/themes/acme/style.css
  hoist push --since remote --delete --confirm-host www.example.com
  hoist push --since-date 2026-11-01 --show-diff
  hoist push -t staging --yes --json`,
	RunE: runPush,
}

func init() {
	addPlanFlags(pushCmd)
	f := pushCmd.Flags()
	f.BoolVar(&pushFlags.delete, "delete", false, "also delete files on the server that were deleted or renamed in git")
	f.BoolVarP(&pushFlags.dryRun, "dry-run", "n", false, "show what would happen without connecting")
	f.BoolVarP(&pushFlags.yes, "yes", "y", false, "skip the confirmation for staging/dev targets")
	f.StringVar(&pushFlags.confirmHost, "confirm-host", "", "confirm a LIVE target by its host name, skipping the prompt")
	f.BoolVar(&pushFlags.trustHost, "trust-host-key", false, "accept and save an unknown SFTP host key")
	f.BoolVar(&pushFlags.force, "force", false, "upload even when files were changed on the server")
	f.BoolVar(&pushFlags.showDiff, "show-diff", false, "print a unified diff for files changed on the server")
	f.BoolVar(&pushFlags.clean, "clean", false, "remove temp files of interrupted runs found next to the uploads")
	f.BoolVar(&pushFlags.json, "json", false, "print the result as JSON (no prompts, no TUI)")
	f.BoolVar(&pushFlags.withIncludes, "with-includes", false, "also upload include-pattern files that differ from the server (range pushes)")
	f.BoolVar(&pushFlags.fast, "fast", false, "with --with-includes: compare include files by size only")
	rootCmd.AddCommand(pushCmd)
}

func runPush(cmd *cobra.Command, args []string) error {
	if pushFlags.json {
		startJSON()
	}
	pl, err := newPlanned(args)
	if err != nil {
		return err
	}
	t := pl.sess.target
	if pushFlags.confirmHost != "" && !hostMatches(pushFlags.confirmHost, t.Host) {
		return usagef("--confirm-host %q does not match the target host", pushFlags.confirmHost)
	}
	if pushFlags.dryRun {
		return dryRun(pl)
	}
	preconfirmed := pushFlags.confirmHost != "" || (pushFlags.yes && !t.IsLive())
	if ui.interactive && !preconfirmed {
		return runPushTUI(pl)
	}
	if !preconfirmed && !ui.stdinTTY {
		return refuseUnconfirmed("push", t.IsLive(), t.Host, pushFlags.yes)
	}
	return pushPlain(pl, preconfirmed)
}

func dryRun(pl *planned) error {
	if planFlags.since == "remote" {
		return usagef("--dry-run never connects, so it cannot read the deploy marker; use hoist status --since remote")
	}
	if err := pl.build(); err != nil {
		return err
	}
	if pushFlags.json {
		emitJSON(jsonRun{jsonPlan: planJSON("push", pl), Result: "dry-run", Drift: []jsonDrift{}, Identical: []string{}, Files: []jsonOutcome{},
			Leftovers: []string{}, Cleaned: []string{}, Warnings: []string{}})
		return nil
	}
	printHeader("push (dry run)", pl)
	printPlan(pl.plan, pushFlags.delete)
	if withIncludes(pl) && pl.rng != nil && len(pl.sess.target.Include) > 0 {
		term.Info("include files are compared with the server only when hoist connects; the dry run leaves them out")
	}
	fmt.Fprintln(term.W, "Dry run: nothing was uploaded or deleted.")
	return nil
}

// refuseUnconfirmed explains the confirmation flags when nobody can be asked.
func refuseUnconfirmed(command string, live bool, host string, yes bool) error {
	if !live {
		return usagef("refusing to %s without confirmation; re-run with --yes", command)
	}
	if yes {
		term.Fail(fmt.Sprintf("refusing to %s to a LIVE target with --yes alone.", command))
	} else {
		term.Fail(fmt.Sprintf("refusing to %s to a LIVE target without confirmation.", command))
	}
	fmt.Fprintf(term.E, "Re-run with:\n  hoist %s --confirm-host %s\n", command, host)
	fmt.Fprintln(term.E, `Or mark the target env = "staging" to allow --yes.`)
	return silentExit(exitUsage)
}

// confirmPlain asks on the terminal.
func confirmPlain(live bool, host, verb string) error {
	if live {
		answer, err := promptLine(fmt.Sprintf("LIVE target. Type the host name (%s) to %s: ", host, verb))
		if err != nil {
			return usageErr(err)
		}
		if !hostMatches(answer, host) {
			fmt.Fprintf(term.E, "Host name did not match; nothing changed.\n")
			return silentExit(exitAbort)
		}
		return nil
	}
	ok, err := promptYesNo(fmt.Sprintf("%s on %s?", strings.ToUpper(verb[:1])+verb[1:], host), false)
	if err != nil {
		return usageErr(err)
	}
	if !ok {
		fmt.Fprintln(term.E, "Aborted; nothing changed.")
		return silentExit(exitAbort)
	}
	return nil
}

// withIncludes reports whether a range push also deploys include files.
func withIncludes(pl *planned) bool {
	return pushFlags.withIncludes || pl.sess.target.IncludeWithRanges
}

// pushOp prepares a push: connect, read the marker, plan, inspect.
func pushOp(ctx context.Context, pl *planned, c remote.Client, inspectDeletes bool, progress func(done, total int)) (*op, error) {
	if err := pl.readMarker(c); err != nil {
		return nil, failure(err)
	}
	if err := pl.build(); err != nil {
		return nil, err
	}
	if err := pl.checkIncludes(ctx, c, withIncludes(pl), pushFlags.fast); err != nil {
		return nil, failure(err)
	}
	o := newOp(pl.sess, c, deploy.KindDeploy)
	o.uploads = append(append([]deploy.Item{}, pl.plan.Uploads...), pl.includes...)
	if inspectDeletes {
		o.deletes = pl.plan.Deletes
	}
	o.prevMarker = pl.markerRaw
	if pl.rng != nil || pl.mode == modeAll {
		o.commit = pl.head()
	}
	o.baseCommit = pl.baseCommit()
	o.baseLabel = "base " + gitdiff.Short(o.baseCommit)
	var blobs *gitdiff.Blobs
	if pl.repo != nil && o.baseCommit != "" {
		b, err := pl.repo.OpenBlobs()
		if err != nil {
			return nil, failure(err)
		}
		blobs = b
		defer blobs.Close()
	}
	o.base, o.baseNote = pl.baseFunc(blobs)
	o.marker = func(uploads int, backupID string) []byte {
		if !pl.complete(uploads) {
			return nil
		}
		m, _ := pl.newMarker(backupID)
		return m
	}
	if pl.empty() {
		return o, nil
	}
	if err := o.inspect(ctx, progress); err != nil {
		return nil, failure(err)
	}
	pl.includes = nil
	for _, it := range o.uploads {
		if it.Include {
			pl.includes = append(pl.includes, it)
		}
	}
	return o, nil
}

func pushPlain(pl *planned, preconfirmed bool) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	t := pl.sess.target
	rep := newRunReport("push", pl)
	conn := newConnector(t, pushFlags.trustHost)
	client, err := conn.dial(ctx)
	if err != nil {
		return rep.fail(failure(err))
	}
	defer client.Close()

	progress := func(done, total int) {
		if done == total && total > 0 {
			fmt.Fprintf(term.E, "checked %d remote %s\n", total, plural(total, "file"))
		}
	}
	o, err := pushOp(ctx, pl, client, pushFlags.delete, progress)
	if err != nil {
		return rep.fail(err)
	}
	rep.refresh(pl)
	printHeader("push", pl)
	fmt.Fprintf(term.W, "%s %s via %s, auth: %s\n\n", term.T.Styles.TextMuted.Render("connected"), t.Host, client.Security(), conn.AuthSource())
	if pl.empty() {
		printPlan(pl.plan, false)
		if pl.includeChanges > 0 && !withIncludes(pl) {
			term.Info(includeHint(pl))
		}
		rep.Result = "nothing"
		return rep.done(nil)
	}
	defer o.discard()
	rep.Backup = o.backupID

	ups, dels := o.uploads, []deploy.Item{}
	if pushFlags.delete {
		dels = o.deletes
	}
	shown := pl.plan
	shown.Uploads = ups
	if len(ups)+len(dels) == 0 && len(o.deletes) == 0 && len(o.identical) > 0 {
		shown.Deletes = nil
	}
	printPlan(shown, pushFlags.delete)
	if pl.includeChanges > 0 && !withIncludes(pl) {
		term.Info(includeHint(pl))
	}
	if n := len(o.identical); n > 0 {
		term.Info(fmt.Sprintf("%d %s already identical on the server; not uploaded", n, plural(n, "file is", "files are")))
		for _, it := range o.identical {
			rep.Identical = append(rep.Identical, it.Rel)
		}
	}
	if o.baseNote != "" {
		term.Warn(o.baseNote)
		rep.Warnings = append(rep.Warnings, o.baseNote)
	}

	if drift := o.drift(ups, dels); len(drift) > 0 {
		for _, st := range drift {
			rep.Drift = append(rep.Drift, jsonDrift{st.Item.Rel, st.Drift})
		}
		if !pushFlags.force {
			printDrift(o, drift, "push")
			rep.Result = "drift"
			return rep.done(silentExit(exitDrift))
		}
		term.Warn(fmt.Sprintf("--force: overwriting %d %s changed on the server; the server copies are in %s", len(drift), plural(len(drift), "file"), relBackup(o)))
	}

	if len(ups)+len(dels) == 0 {
		fmt.Fprintln(term.W, "Nothing to hoist: the server already has every planned file. The deploy marker was not changed.")
		rep.Result = "nothing"
		return rep.done(nil)
	}

	clean := pushFlags.clean
	if n := len(o.insp.Leftovers); n > 0 {
		rep.Leftovers = o.insp.Leftovers
		clean = offerCleanup(o.insp.Leftovers)
	}
	if !preconfirmed {
		if err := confirmPlain(t.IsLive(), t.Host, "upload"); err != nil {
			return rep.done(err)
		}
	}
	return executePlain(ctx, o, ups, dels, clean, rep)
}

// offerCleanup lists leftover temp files and asks to remove them when possible.
func offerCleanup(leftovers []string) bool {
	n := len(leftovers)
	term.Warn(fmt.Sprintf("%d temp %s from an interrupted run next to the planned files:", n, plural(n, "file", "files")))
	for _, p := range leftovers {
		fmt.Fprintf(term.E, "  %s\n", p)
	}
	if pushFlags.clean {
		return true
	}
	if ui.stdinTTY {
		ok, _ := prompt.YesNo("Remove them before uploading?", false)
		return ok
	}
	fmt.Fprintln(term.E, "Left in place; pass --clean or run hoist clean to remove them.")
	return false
}

func printDrift(o *op, drift []deploy.State, verb string) {
	st := term.T.Styles
	fmt.Fprintln(term.W, st.SectionHeader.Render(fmt.Sprintf("CHANGED ON THE SERVER (%d %s, nothing was changed):", len(drift), plural(len(drift), "file"))))
	for _, d := range drift {
		fmt.Fprintf(term.W, "  %s  %s  %s\n", st.TextDanger.Render("!"), d.Item.Rel, st.TextMuted.Render("("+d.Drift+")"))
	}
	fmt.Fprintln(term.W)
	if pushFlags.showDiff || rollbackFlags.showDiff {
		for _, d := range drift {
			if diff := o.diff(d); diff != "" {
				fmt.Fprintln(term.W, colorDiff(diff))
				fmt.Fprintln(term.W)
			}
		}
	} else {
		fmt.Fprintf(term.W, "Re-run with --show-diff to see the differences, or --force to %s anyway.\n", verb)
	}
}

func colorDiff(d string) string {
	st := term.T.Styles
	lines := strings.Split(d, "\n")
	for i, l := range lines {
		switch {
		case strings.HasPrefix(l, "+++"), strings.HasPrefix(l, "---"):
			lines[i] = st.SectionHeader.Render(l)
		case strings.HasPrefix(l, "+"):
			lines[i] = st.DiffAdd.UnsetBold().Render(l)
		case strings.HasPrefix(l, "-"):
			lines[i] = st.DiffDelete.UnsetBold().Render(l)
		case strings.HasPrefix(l, "@@"):
			lines[i] = st.TextMuted.Render(l)
		}
	}
	return strings.Join(lines, "\n")
}

func relBackup(o *op) string {
	return strings.TrimPrefix(o.backupDir, o.sess.project.Root+string(os.PathSeparator))
}

func executePlain(ctx context.Context, o *op, ups, dels []deploy.Item, clean bool, rep *runReport) error {
	st := term.T.Styles
	start := time.Now()
	n := len(ups) + len(dels)
	stage := deploy.Stage(-1)
	out, written := o.execute(ctx, ups, dels, clean, func(e deploy.Event) {
		if e.Index < 0 || e.Status == deploy.Running {
			if e.Stage != stage && e.Stage != deploy.StageClean {
				stage = e.Stage
				fmt.Fprintln(term.W, st.TextMuted.Render(stageTitle(e.Stage, o.sess.target.TempFile())))
			}
			return
		}
		prefix := fmt.Sprintf("[%d/%d]", e.Index+1, n)
		switch e.Status {
		case deploy.Staged:
			fmt.Fprintf(term.W, "%s %s %-6s  %s (%s)\n", prefix, st.TextMuted.Render("tmp"), e.Item.Op, e.Item.Rel, format.Size(e.Item.Size))
		case deploy.Done:
			fmt.Fprintf(term.W, "%s %s %-6s  %s\n", prefix, st.TextSuccess.Render("OK "), e.Item.Op, e.Item.Rel)
		case deploy.Failed:
			fmt.Fprintf(term.W, "%s %s %-6s  %s — %v\n", prefix, st.TextDanger.Render("ERR"), e.Item.Op, e.Item.Rel, e.Err)
		case deploy.RolledBack:
			fmt.Fprintf(term.W, "%s %s %-6s  %s (original restored)\n", prefix, st.TextWarning.Render("<- "), e.Item.Op, e.Item.Rel)
		}
	})
	o.finish(&out)
	rep.outcome(out, written)
	sum := deploy.Summarize(out.Results)
	took := format.Duration(time.Since(start))
	fmt.Fprintln(term.W)
	for _, p := range out.Cleaned {
		term.Info("removed leftover " + p)
	}
	for _, w := range out.Warnings {
		term.Warn(w)
	}
	switch out.State {
	case deploy.Complete:
		fmt.Fprintf(term.W, "SUMMARY: %s — %d uploaded (%s), %d deleted (%s)\n", st.TextSuccess.Render("COMPLETE"), sum.Uploaded, format.Size(sum.Bytes), sum.Deleted, took)
		if written != nil {
			fmt.Fprintf(term.W, "Deploy marker updated. Backup: %s (hoist rollback %s)\n", o.backupID, o.backupID)
		} else if o.kind == deploy.KindDeploy {
			fmt.Fprintf(term.W, "Deploy marker not updated (partial deploy). Backup: %s\n", o.backupID)
		} else {
			fmt.Fprintf(term.W, "Backup: %s (hoist rollback %s)\n", o.backupID, o.backupID)
		}
	case deploy.Unchanged:
		word := "FAILED"
		if ctx.Err() != nil {
			word = "ABORTED"
		}
		fmt.Fprintf(term.W, "SUMMARY: %s — %v. Nothing on the server was changed; temp files were removed (%s)\n", st.TextDanger.Render(word), out.Err, took)
	case deploy.Restored:
		fmt.Fprintf(term.W, "SUMMARY: %s — %v. The %d files already swapped were restored from the backup; the server is as before (%s)\n",
			st.TextDanger.Render("FAILED DURING SWAP"), out.Err, sum.RolledBack, took)
	case deploy.Inconsistent:
		fmt.Fprintf(term.W, "SUMMARY: %s — %v, and restoring failed for:\n", st.TextDanger.Render("SERVER IN A MIXED STATE"), out.Err)
		for _, e := range out.RestoreErrs {
			fmt.Fprintf(term.W, "  %v\n", e)
		}
		fmt.Fprintf(term.W, "The originals are in %s. Fix the cause and run: hoist rollback %s\n", relBackup(o), o.backupID)
	case deploy.MarkerFailed:
		fmt.Fprintf(term.W, "SUMMARY: %s — all files are live, but %v\nThe next --since remote uses the previous marker. Backup: %s\n", st.TextWarning.Render("MARKER NOT WRITTEN"), out.Err, o.backupID)
	}
	code := exitCode(out, ctx.Err() != nil)
	if code == exitOK {
		return rep.done(nil)
	}
	return rep.done(silentExit(code))
}

func stageTitle(s deploy.Stage, temp bool) string {
	switch s {
	case deploy.StageUpload:
		if !temp {
			return "uploading (no temp files: use_temp_file = false)"
		}
		return "phase 1: uploading to temp names"
	case deploy.StageSwap:
		return "phase 2: renaming into place"
	case deploy.StageDelete:
		return "deleting"
	case deploy.StageMarker:
		return "writing deploy marker"
	case deploy.StageRestore:
		return "restoring originals from the backup"
	}
	return s.String()
}

// runReport collects the --json result of push and rollback.
type runReport struct {
	jsonRun
}

func newRunReport(command string, pl *planned) *runReport {
	r := &runReport{jsonRun{Drift: []jsonDrift{}, Identical: []string{}, Files: []jsonOutcome{}, Leftovers: []string{}, Cleaned: []string{}, Warnings: []string{}}}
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
		r.Written, _ = deploy.ParseMarker(written)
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
	if jsonW == nil {
		return err
	}
	r.ExitCode = exitOK
	var ee *exitError
	if errors.As(err, &ee) {
		r.ExitCode = ee.code
	} else if err != nil {
		r.ExitCode = exitFailure
	}
	if r.Result == "" && err != nil {
		r.Result = "error"
		if r.Error == "" {
			r.Error = err.Error()
		}
	}
	emitJSON(r.jsonRun)
	return err
}
