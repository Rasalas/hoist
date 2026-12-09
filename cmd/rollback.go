package cmd

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"

	"github.com/rasalas/hoist/internal/config"
	"github.com/rasalas/hoist/internal/deploy"
	"github.com/rasalas/hoist/internal/gitdiff"
	"github.com/rasalas/hoist/internal/remote"
	"github.com/rasalas/hoist/internal/term"
	"github.com/rasalas/hoist/internal/ui/tui"
	"github.com/spf13/cobra"
)

var rollbackFlags struct {
	list        bool
	dryRun      bool
	yes         bool
	confirmHost string
	trustHost   bool
	force       bool
	showDiff    bool
	json        bool
}

var rollbackCmd = &cobra.Command{
	Use:   "rollback [backup-id]",
	Short: "Undo a push from its backup in .hoist/backups",
	Long: `Put back the server files a push replaced or deleted, remove the files it
created and restore the previous deploy marker. Without an id, hoist picks the
newest completed push or hoist edit to the target that was not rolled back yet,
so repeated rollbacks walk back through the history.

A rollback is checked and confirmed like a push: hoist first compares the
server with what the push wrote and stops (exit 3) if files changed since,
unless --force is given. The rollback makes its own backup, so it can be
undone with hoist rollback <its id>.`,
	Example: `  hoist rollback --list
  hoist rollback
  hoist rollback 20261210T093000Z-production --confirm-host www.example.com
  hoist rollback -t staging --yes --json`,
	Args: cobra.MaximumNArgs(1),
	RunE: runRollback,
}

func init() {
	f := rollbackCmd.Flags()
	f.BoolVar(&rollbackFlags.list, "list", false, "list backups instead of rolling back")
	f.BoolVarP(&rollbackFlags.dryRun, "dry-run", "n", false, "show what would be restored without connecting")
	f.BoolVarP(&rollbackFlags.yes, "yes", "y", false, "skip the confirmation for staging/dev targets")
	f.StringVar(&rollbackFlags.confirmHost, "confirm-host", "", "confirm a LIVE target by its host name, skipping the prompt")
	f.BoolVar(&rollbackFlags.trustHost, "trust-host-key", false, "accept and save an unknown SFTP host key")
	f.BoolVar(&rollbackFlags.force, "force", false, "roll back even when files changed on the server since the push")
	f.BoolVar(&rollbackFlags.showDiff, "show-diff", false, "print a unified diff for files changed on the server")
	f.BoolVar(&rollbackFlags.json, "json", false, "print the result as JSON (no prompts, no TUI)")
	rootCmd.AddCommand(rollbackCmd)
}

func runRollback(cmd *cobra.Command, args []string) error {
	if rollbackFlags.json {
		startJSON()
	}
	p, err := loadProject()
	if err != nil {
		return err
	}
	backups := deploy.Backups{Dir: filepath.Join(p.Root, config.BackupsDir)}
	if rollbackFlags.list {
		return listBackups(backups, flags.target)
	}
	var m *deploy.Manifest
	name := flags.target
	if len(args) == 1 {
		if m, err = backups.Load(args[0]); err != nil {
			return usageErr(err)
		}
		if name != "" && name != m.Target {
			return usagef("backup %s belongs to target %q, not %q", m.ID, m.Target, name)
		}
		name = m.Target
	}
	t, err := p.Target(name)
	if err != nil {
		return usageErr(err)
	}
	if m == nil {
		if m, err = backups.Latest(t.Name); err != nil {
			return usageErr(err)
		}
	}
	switch {
	case m.State == deploy.StateUnchanged || m.State == deploy.StateRestored:
		return usagef("backup %s: that run left the server unchanged; nothing to roll back", m.ID)
	case m.RolledBackBy != "" && !rollbackFlags.force:
		return usagef("backup %s was already rolled back by %s (pass --force to apply it again)", m.ID, m.RolledBackBy)
	case m.RemoteRoot != t.RemoteRoot:
		return usagef("backup %s was taken from %s, but target %s now points at %s", m.ID, m.RemoteRoot, t.Name, t.RemoteRoot)
	}
	for _, w := range p.Warnings {
		term.Warn(w)
	}
	s := &session{project: p, target: t}
	rp, err := deploy.PlanRollback(m, backups.Path(m.ID))
	if err != nil {
		return failure(err)
	}
	if rollbackFlags.confirmHost != "" && !hostMatches(rollbackFlags.confirmHost, t.Host) {
		return usagef("--confirm-host %q does not match the target host", rollbackFlags.confirmHost)
	}
	if rollbackFlags.dryRun {
		printRollbackHeader(s, m, nil)
		printPlan(deploy.Plan{Uploads: rp.Uploads, Deletes: rp.Deletes}, true)
		fmt.Fprintln(term.W, "Dry run: nothing was changed.")
		return nil
	}
	preconfirmed := rollbackFlags.confirmHost != "" || (rollbackFlags.yes && !t.IsLive())
	if ui.interactive && !preconfirmed {
		return rollbackTUI(s, m, rp)
	}
	if !preconfirmed && !ui.stdinTTY {
		return refuseUnconfirmed("rollback", t.IsLive(), t.Host, rollbackFlags.yes)
	}
	return rollbackPlain(s, m, rp, preconfirmed)
}

func listBackups(b deploy.Backups, target string) error {
	all, err := b.List(target)
	if err != nil {
		return failure(err)
	}
	if rollbackFlags.json {
		if all == nil {
			all = []*deploy.Manifest{}
		}
		emitJSON(map[string]any{"schema": jsonSchema, "command": "rollback", "backups": all})
		return nil
	}
	if len(all) == 0 {
		fmt.Fprintln(term.W, "No backups in "+b.Dir)
		return nil
	}
	fmt.Fprintf(term.W, "%-32s  %-12s  %-8s  %-12s  %-7s  %5s  %s\n", "ID", "TARGET", "KIND", "STATE", "COMMIT", "FILES", "NOTE")
	for _, m := range all {
		note := ""
		switch {
		case m.RolledBackBy != "":
			note = "rolled back by " + m.RolledBackBy
		case m.RollsBack != "":
			note = "undid " + m.RollsBack
		case m.Snapshot != "":
			note = "restored " + m.Snapshot
		}
		fmt.Fprintf(term.W, "%-32s  %-12s  %-8s  %-12s  %-7s  %5d  %s\n", m.ID, m.Target, m.Kind, m.State, orDash(gitdiff.Short(m.Commit)), len(m.Entries), note)
	}
	return nil
}

func printRollbackHeader(s *session, m *deploy.Manifest, current *deploy.Marker) {
	st := term.T.Styles
	t := s.target
	badge := envLabel(t)
	if !term.T.Plain {
		badge = st.BadgeStaging.Render(badge)
		if t.IsLive() {
			badge = st.BadgeLive.Render(envLabel(t))
		}
	}
	label := func(x string) string { return st.TextMuted.Render(fmt.Sprintf("%-9s", x)) }
	fmt.Fprintln(term.W, st.AppTitle.Render("hoist rollback"))
	fmt.Fprintf(term.W, "%s %s  %s\n", label("target:"), badge, t.URL())
	fmt.Fprintf(term.W, "%s %s (%s)\n", label("config:"), t.Name, s.project.Source)
	fmt.Fprintf(term.W, "%s %s (%s, %s, commit %s)\n", label("backup:"), m.ID, m.Kind, m.State, gitdiff.Short(m.Commit))
	if current != nil {
		fmt.Fprintf(term.W, "%s %s, %s\n", label("deployed:"), gitdiff.Short(current.Commit), markerSummary(current))
	}
	fmt.Fprintln(term.W)
}

// rollbackOp connects the rollback plan to the server and checks it.
func rollbackOp(ctx context.Context, s *session, c remote.Client, m *deploy.Manifest, rp deploy.RollbackPlan, progress func(done, total int)) (*op, *deploy.Marker, error) {
	current, raw, err := deploy.ReadMarker(c, s.target.RemoteRoot)
	if err != nil {
		return nil, nil, failure(err)
	}
	if !rollbackFlags.force {
		if err := markerMatches(m, current, raw); err != nil {
			return nil, current, err
		}
	}
	o := newOp(s, c, deploy.KindRollback)
	o.uploads, o.deletes = rp.Uploads, rp.Deletes
	o.base = func(it deploy.Item) (deploy.Expect, error) { return rp.Expect[it.Remote], nil }
	o.baseLabel = "as pushed"
	o.rollsBack, o.prevMarker = m.ID, raw
	if pm, err := deploy.ParseMarker(rp.Marker); err == nil {
		o.commit = pm.Commit
	}
	o.removeMarker, o.removeDirs = rp.RemoveMarker, rp.RemoveDirs
	if rp.Marker != nil {
		marker := rp.Marker
		o.marker = func(int, string) []byte { return marker }
	}
	if err := o.inspect(ctx, progress); err != nil {
		return nil, current, failure(err)
	}
	return o, current, nil
}

// markerMatches refuses to roll back a push that a later deploy built on.
func markerMatches(m *deploy.Manifest, current *deploy.Marker, raw []byte) error {
	expected := m.PreviousMarker
	if m.WroteMarker {
		expected = m.WrittenMarker
	}
	if sameJSON(raw, expected) {
		return nil
	}
	what := "no deploy marker"
	if current != nil {
		what = fmt.Sprintf("commit %s, %s, backup %q", gitdiff.Short(current.Commit), markerSummary(current), current.Backup)
	}
	term.Fail(fmt.Sprintf("the server's deploy marker does not belong to backup %s (it shows %s).", m.ID, what))
	fmt.Fprintln(term.E, "Someone deployed after it, so rolling it back would mix versions. Roll back the later deploy first, or pass --force.")
	return silentExit(exitDrift)
}

// sameJSON compares ignoring layout: the manifest stores the marker re-indented.
func sameJSON(a, b []byte) bool {
	var ca, cb bytes.Buffer
	if json.Compact(&ca, a) != nil || json.Compact(&cb, b) != nil {
		return bytes.Equal(bytes.TrimSpace(a), bytes.TrimSpace(b))
	}
	return bytes.Equal(ca.Bytes(), cb.Bytes())
}

func rollbackPlain(s *session, m *deploy.Manifest, rp deploy.RollbackPlan, preconfirmed bool) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	t := s.target
	rep := newRunReport("rollback", nil)
	rep.jsonPlan = jsonPlan{Schema: jsonSchema, Command: "rollback", Target: targetJSON(t), Uploads: filesJSON(rp.Uploads), Deletes: filesJSON(rp.Deletes), Skipped: []jsonSkip{}, Includes: []jsonFile{}}
	rep.RollsBack = m.ID
	client, err := newConnector(t, rollbackFlags.trustHost).dial(ctx)
	if err != nil {
		return rep.fail(failure(err))
	}
	defer client.Close()
	o, current, err := rollbackOp(ctx, s, client, m, rp, nil)
	rep.MarkerChecked, rep.Marker = true, current
	if err != nil {
		var ee *exitError
		if errors.As(err, &ee) && ee.code == exitDrift {
			rep.Result = "drift"
		}
		return rep.done(err)
	}
	defer o.discard()
	rep.Backup = o.backupID
	printRollbackHeader(s, m, current)
	printPlan(deploy.Plan{Uploads: o.uploads, Deletes: o.deletes}, true)
	for _, it := range o.identical {
		rep.Identical = append(rep.Identical, it.Rel)
	}
	if n := len(o.identical); n > 0 {
		term.Info(fmt.Sprintf("%d %s already restored on the server", n, plural(n, "file is", "files are")))
	}
	if drift := o.drift(o.uploads, o.deletes); len(drift) > 0 {
		for _, st := range drift {
			rep.Drift = append(rep.Drift, jsonDrift{st.Item.Rel, st.Drift})
		}
		if !rollbackFlags.force {
			printDrift(o, drift, "roll back")
			rep.Result = "drift"
			return rep.done(silentExit(exitDrift))
		}
		term.Warn(fmt.Sprintf("--force: replacing %d %s changed on the server since the push", len(drift), plural(len(drift), "file")))
	}
	if len(o.uploads)+len(o.deletes) == 0 {
		fmt.Fprintln(term.W, "Nothing to roll back: the server already matches the state before "+m.ID+".")
		rep.Result = "nothing"
		return rep.done(nil)
	}
	if !preconfirmed {
		if err := confirmPlain(t.IsLive(), t.Host, "roll back"); err != nil {
			return rep.done(err)
		}
	}
	err = executePlain(ctx, o, o.uploads, o.deletes, false, rep)
	if o.kept && o.executed {
		markRolledBack(o, m)
	}
	return err
}

// markRolledBack records a completed rollback on the original backup.
func markRolledBack(o *op, m *deploy.Manifest) {
	cur, err := o.backups.Load(o.backupID)
	if err != nil || cur.State != deploy.StateDeployed {
		return
	}
	m.RolledBackBy = o.backupID
	if err := o.backups.Save(m); err != nil {
		term.Warn("could not mark " + m.ID + " as rolled back: " + err.Error())
	}
}

func rollbackTUI(s *session, m *deploy.Manifest, rp deploy.RollbackPlan) error {
	var o *op
	info := targetInfo(s)
	info.Extra = "backup: " + m.ID
	in := tui.PushInput{
		Theme: term.T, Target: info, Title: "rollback", Verb: "Roll back", DeletesArmed: true, DeleteTitle: "FILES THE PUSH CREATED",
		Force: rollbackFlags.force, Temp: s.target.TempFile(), Connect: tuiConnect(s.target, rollbackFlags.trustHost, false),
		Prepare: func(ctx context.Context, c remote.Client, progress func(string)) (*tui.Review, error) {
			var err error
			var current *deploy.Marker
			o, current, err = rollbackOp(ctx, s, c, m, rp, func(done, total int) {
				progress(fmt.Sprintf("Backing up and checking server files: %d of %d", done, total))
			})
			if err != nil {
				return nil, err
			}
			r := reviewOf(o, o.uploads, o.deletes)
			r.RangeLabel = "undo " + m.ID
			if current != nil {
				r.Extra = fmt.Sprintf("backup: %s %s deployed: %s", m.ID, term.T.Glyphs.Sep, gitdiff.Short(current.Commit))
			}
			if len(o.uploads)+len(o.deletes) == 0 {
				r.Empty = "Nothing to roll back: the server already matches the state before " + m.ID + "."
			}
			return r, nil
		},
		Execute: func(ctx context.Context, c remote.Client, ups, dels []deploy.Item, clean bool, on func(deploy.Event)) deploy.Outcome {
			out, _ := o.execute(ctx, ups, dels, clean, on)
			return out
		},
	}
	res, err := tui.RunPush(in)
	if res.Client != nil {
		defer res.Client.Close()
	}
	ferr := finishTUI(res, err, o, "roll back")
	if o != nil && o.kept && res.Outcome != nil {
		markRolledBack(o, m)
	}
	return ferr
}

func orDash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}
