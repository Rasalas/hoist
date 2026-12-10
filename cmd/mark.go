package cmd

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"time"

	"github.com/rasalas/hoist/internal/deploy"
	"github.com/rasalas/hoist/internal/gitdiff"
	"github.com/rasalas/hoist/internal/meta"
	"github.com/rasalas/hoist/internal/remote"
	"github.com/rasalas/hoist/internal/ui/view"
	"github.com/spf13/cobra"
)

type markOptions struct {
	yes       bool
	force     bool
	trustHost bool
	json      bool
	plan      bool
	apply     string
}

func newMarkCmd(c *cli) *cobra.Command {
	o := &markOptions{}
	cmd := &cobra.Command{
		Use:   "mark [commit]",
		Short: "Record a commit as deployed once the server matches it",
		Long: `Write the deploy marker for a commit (default HEAD) without uploading
anything, for a server that was deployed by other means. hoist first compares
every file of the commit with the server, like hoist verify, and writes the
marker only when all of them match; a mismatch exits 3.

--force writes the marker anyway after confirmation; the marker then says
"mark": "forced". The marker write is backed up, so hoist rollback puts the
previous marker back. Confirmation works like push: a LIVE target without a
terminal needs --plan and --apply.`,
		Example: `  hoist mark
  hoist mark v1.4.0
  hoist mark --plan --json && hoist mark --apply 3f9c2a1b
  hoist mark -t staging --yes`,
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error { return c.runMark(cmd, args, o) },
	}
	f := cmd.Flags()
	f.BoolVarP(&o.yes, "yes", "y", false, "skip the confirmation for staging/dev targets")
	f.BoolVar(&o.force, "force", false, "write the marker even when files do not match")
	f.BoolVar(&o.trustHost, "trust-host-key", false, "accept and save an unknown SFTP host key")
	f.BoolVar(&o.json, "json", false, "print the result as JSON (no prompts)")
	addPlanApplyFlags(cmd, &o.plan, &o.apply)
	return cmd
}

func (c *cli) runMark(cmd *cobra.Command, args []string, o *markOptions) error {
	if o.json {
		c.startJSON()
	}
	pl, err := c.newPlanned(rangeFlags{}, nil)
	if err != nil {
		return err
	}
	s, t := pl.sess, pl.sess.target
	if pl.repo == nil {
		return usagef("hoist mark needs a git repository")
	}
	var saved *savedPlan
	if o.apply != "" {
		if err := applyConflicts(cmd, args); err != nil {
			return err
		}
		if saved, err = c.loadPlan(s.project.Root, o.apply, "mark"); err != nil {
			return err
		}
		if err := saved.checkTarget(t); err != nil {
			return err
		}
		args, o.force = []string{saved.Commit}, saved.Options.Force
	}
	ref := "HEAD"
	if len(args) == 1 {
		ref = args[0]
	}
	rg, err := pl.repo.ResolveExact(ref, ref)
	if saved != nil {
		ref = gitdiff.Short(saved.Commit)
	}
	if err != nil {
		return usageErr(err)
	}
	commit := rg.Base
	if saved == nil {
		if err := c.confirmable("mark", t.IsLive(), o.yes, o.plan); err != nil {
			return err
		}
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	rep := c.newRunReport("mark", nil)
	rep.jsonPlan = jsonPlan{Schema: jsonSchema, Command: "mark", Target: targetJSON(t), Uploads: []jsonFile{}, Deletes: []jsonFile{}, Skipped: []jsonSkip{}, Includes: []jsonFile{}}
	rep.Commit = commit
	scr := c.newScreen("mark", projectMeta(s))
	defer scr.stop()
	client, conn, err := scr.connect(ctx, t, o.trustHost)
	if err != nil {
		return rep.fail(failure(err))
	}
	defer client.Close()
	scr.spin("Reading the deploy marker")
	current, raw, err := meta.Store{C: client, Root: t.RemoteRoot}.ReadMarker(ctx)
	scr.stop()
	rep.MarkerChecked, rep.Marker = err == nil, current
	scr.print(scr.targetCard(s, append(connStatus(client, conn), markerPart(current, err == nil)...)))
	if err != nil {
		return rep.fail(failure(err))
	}

	vr, err := markVerify(ctx, scr, pl, client, ref, commit)
	if err != nil {
		return rep.fail(err)
	}
	rep.Verify = &vr
	matched := len(vr.Problems) == 0
	if !matched && !o.force {
		rep.Result = "mismatch"
		scr.verifyCard(pl, vr, view.Muted("nothing was written; hoist mark --force writes the marker anyway"))
		return rep.done(silentExit(exitDrift))
	}
	if matched {
		scr.verifyCard(pl, vr)
	} else {
		scr.notice(fmt.Sprintf("--force: %d of %d files do not match %s", len(vr.Problems), vr.Checked, gitdiff.Short(commit)),
			view.Muted("the marker will say \"mark\": \"forced\"; hoist verify lists the differences"))
	}
	if current != nil && current.Commit == commit && matched && saved == nil {
		scr.message(true, "Nothing to do: the deploy marker already names "+gitdiff.Short(commit))
		rep.Result = "nothing"
		return rep.done(nil)
	}

	run := newOp(s, client, deploy.KindMark)
	run.spec.Commit, run.spec.PrevMarker = commit, raw
	mark := "verified"
	if !matched {
		mark = "forced"
	}
	branch := ""
	if head, err := pl.repo.ResolveExact("HEAD", "HEAD"); err == nil && head.Head == commit {
		branch = pl.repo.Branch()
	}
	newMarker := func(backupID string) []byte {
		m := &meta.Marker{Schema: meta.MarkerSchema, Commit: commit, Branch: branch, DeployedAt: time.Now().UTC().Truncate(time.Second),
			User: localUser(), HoistVersion: Version, Target: t.Name, Backup: backupID, Mark: mark}
		return m.Encode()
	}
	run.spec.Marker = func(in deploy.MarkerInput) ([]byte, bool) { return newMarker(in.BackupID), false }
	if err := run.inspect(ctx, nil); err != nil {
		return rep.fail(failure(err))
	}
	defer run.discard()
	rep.Backup = run.backupID()
	f := &flow{scr: scr, o: run, rep: rep, verb: "Mark", force: o.force, yes: o.yes && !t.IsLive(),
		extra: 1, done: "deploy marker written",
		plan: view.Plan{Title: "Mark", Meta: []string{pl.repo.Describe(commit)},
			Notes: []view.Part{view.Muted(markerChange(current, newMarker("")))}},
		ask: func(int, int, int64) string {
			return "Record " + gitdiff.Short(commit) + " as deployed on " + t.Name + "?"
		}}
	switch {
	case saved != nil:
		return saved.apply(ctx, f)
	case o.plan:
		return savePlanFor(f, "mark", nil)
	}
	a, err := f.confirm("mark")
	if err != nil {
		return rep.done(err)
	}
	return f.execute(ctx, a)
}

// markVerify compares every file of commit with the server, like hoist verify.
func markVerify(ctx context.Context, scr *screen, pl *planned, c remote.Client, ref, commit string) (jsonVerify, error) {
	rep := jsonVerify{Schema: jsonSchema, Command: "verify", Target: targetJSON(pl.sess.target), Ref: ref, Commit: commit, Scope: "all",
		Problems: []deploy.Check{}, Extra: []deploy.Check{}}
	blobs, err := pl.repo.OpenBlobs()
	if err != nil {
		return rep, failure(err)
	}
	defer blobs.Close()
	wants, err := verifyWants(pl, nil, commit, blobs, &rep)
	if err != nil {
		return rep, err
	}
	checks, err := deploy.Verify(ctx, c, wants, false, func(done, total int) {
		scr.spin(fmt.Sprintf("Comparing with the server  %d of %d", done, total))
	})
	scr.stop()
	if err != nil {
		return rep, failure(err)
	}
	rep.Checked = len(checks)
	for _, ch := range checks {
		if ch.Status != deploy.VerifyOK {
			rep.Problems = append(rep.Problems, ch)
		}
	}
	rep.Result, rep.ExitCode = "match", exitOK
	if len(rep.Problems) > 0 {
		rep.Result, rep.ExitCode = "mismatch", exitDrift
	}
	return rep, nil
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
