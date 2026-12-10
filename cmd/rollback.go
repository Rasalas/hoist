package cmd

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"path"
	"path/filepath"
	"strings"

	"github.com/rasalas/hoist/internal/app"
	"github.com/rasalas/hoist/internal/config"
	"github.com/rasalas/hoist/internal/deploy"
	"github.com/rasalas/hoist/internal/gitdiff"
	"github.com/rasalas/hoist/internal/meta"
	"github.com/rasalas/hoist/internal/remote"
	"github.com/rasalas/hoist/internal/term"
	"github.com/rasalas/hoist/internal/ui/view"
	"github.com/spf13/cobra"
)

type rollbackOptions struct {
	list        bool
	dryRun      bool
	yes         bool
	confirmHost string
	trustHost   bool
	force       bool
	showDiff    bool
	json        bool
	plan        bool
	apply       string
}

func newRollbackCmd(c *cli) *cobra.Command {
	o := &rollbackOptions{}
	cmd := &cobra.Command{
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
  hoist rollback 20261210T093000Z-production
  hoist rollback --plan --json && hoist rollback --apply 3f9c2a1b
  hoist rollback -t staging --yes --json`,
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error { return c.runRollback(cmd, args, o) },
	}
	f := cmd.Flags()
	f.BoolVar(&o.list, "list", false, "list backups instead of rolling back")
	f.BoolVarP(&o.dryRun, "dry-run", "n", false, "show what would be restored without connecting")
	f.BoolVarP(&o.yes, "yes", "y", false, "skip the confirmation for staging/dev targets")
	f.StringVar(&o.confirmHost, "confirm-host", "", "removed; use --plan and --apply")
	_ = f.MarkHidden("confirm-host")
	f.BoolVar(&o.trustHost, "trust-host-key", false, "accept and save an unknown SFTP host key")
	f.BoolVar(&o.force, "force", false, "roll back even when files changed on the server since the push")
	f.BoolVar(&o.showDiff, "show-diff", false, "print a unified diff for files changed on the server")
	f.BoolVar(&o.json, "json", false, "print the result as JSON (no prompts, no TUI)")
	addPlanApplyFlags(cmd, &o.plan, &o.apply)
	return cmd
}

func (c *cli) runRollback(cmd *cobra.Command, args []string, o *rollbackOptions) error {
	if err := confirmHostRemoved("rollback", o.confirmHost); err != nil {
		return err
	}
	if o.json {
		c.startJSON()
	}
	p, err := c.loadProject()
	if err != nil {
		return err
	}
	backups := deploy.Backups{Dir: filepath.Join(p.Root, config.BackupsDir)}
	if o.list {
		return c.listBackups(backups, c.flags.target)
	}
	var saved *savedPlan
	if o.apply != "" {
		if err := applyConflicts(cmd, args); err != nil {
			return err
		}
		if saved, err = c.loadPlan(p.Root, o.apply, "rollback"); err != nil {
			return err
		}
		args = []string{saved.RollsBack}
		o.force = saved.Options.Force
	}
	var m *deploy.Manifest
	name := c.flags.target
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
	case m.RolledBackBy != "" && !o.force:
		return usagef("backup %s was already rolled back by %s (pass --force to apply it again)", m.ID, m.RolledBackBy)
	case m.RemoteRoot != t.RemoteRoot && m.Kind != deploy.KindMkdir:
		return usagef("backup %s was taken from %s, but target %s now points at %s", m.ID, m.RemoteRoot, t.Name, t.RemoteRoot)
	}
	for _, w := range p.Warnings {
		term.Warn(w)
	}
	strategy, err := app.RollbackStrategy(m)
	if err != nil {
		return usageErr(err)
	}
	s := &session{cli: c, project: p, target: t, strategy: strategy}
	rp, err := strategy.PlanRollback(m, backups.Path(m.ID))
	if err != nil {
		return failure(err)
	}
	if saved != nil {
		if err := saved.checkTarget(t); err != nil {
			return err
		}
	}
	if o.dryRun {
		scr := c.newScreen("rollback", projectMeta(s)+" "+term.T.Glyphs.Sep+" dry run")
		scr.print(scr.targetCard(s, []view.Part{view.Muted("backup " + m.ID + " " + term.T.Glyphs.Sep + " " + m.Kind + ", " + string(m.State))}))
		var files, dels []view.File
		for _, it := range rp.Uploads {
			files = append(files, view.File{Path: it.Rel, Sym: view.Modified, Size: it.Size})
		}
		for _, it := range rp.Deletes {
			dels = append(dels, view.File{Path: it.Rel, Sym: view.Removed})
		}
		scr.print(view.PlanCard(term.T, view.Plan{Title: "Rollback", Meta: []string{"undo " + m.ID, view.Summary(term.T, files)}, Files: files, Deletes: dels}, term.Width))
		fmt.Fprintln(term.W, term.T.Styles.Muted.Render("Dry run: nothing was changed."))
		return nil
	}
	if saved == nil {
		if err := c.confirmable("rollback", t.IsLive(), o.yes, o.plan); err != nil {
			return err
		}
	}
	return rollbackRun(s, o, m, rp, saved)
}

func (c *cli) listBackups(b deploy.Backups, target string) error {
	all, err := b.List(target)
	if err != nil {
		return failure(err)
	}
	if c.jsonW != nil {
		if all == nil {
			all = []*deploy.Manifest{}
		}
		c.emitJSON(map[string]any{"schema": jsonSchema, "command": "rollback", "backups": all})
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

// rollbackOp connects the rollback plan to the server and checks it.
func rollbackOp(ctx context.Context, s *session, c remote.Client, force bool, m *deploy.Manifest, rp deploy.RollbackPlan, progress func(done, total int)) (*op, *meta.Marker, error) {
	current, raw, err := meta.Store{C: c, Root: s.target.RemoteRoot}.ReadMarker(ctx)
	if err != nil {
		return nil, nil, failure(err)
	}
	if !force && m.Kind != deploy.KindMkdir {
		if err := markerMatches(m, current, raw); err != nil {
			return nil, current, err
		}
	}
	o := newOp(s, c, deploy.KindRollback)
	o.spec.Uploads, o.spec.Deletes = rp.Uploads, rp.Deletes
	o.spec.Base = func(it deploy.Item) (deploy.Expect, error) { return rp.Expect[it.Remote], nil }
	o.baseLabel = "as pushed"
	o.spec.RollsBack, o.spec.PrevMarker = m.ID, raw
	if pm, err := meta.ParseMarker(rp.Marker); err == nil {
		o.spec.Commit = pm.Commit
	}
	o.spec.RemoveDirs = rp.RemoveDirs
	if rp.Marker != nil || rp.RemoveMarker {
		o.spec.Marker = func(deploy.MarkerInput) ([]byte, bool) { return rp.Marker, rp.RemoveMarker }
	}
	if err := o.inspect(ctx, progress); err != nil {
		return nil, current, failure(err)
	}
	return o, current, nil
}

// markerMatches refuses to roll back a push that a later deploy built on.
func markerMatches(m *deploy.Manifest, current *meta.Marker, raw []byte) error {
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

func rollbackRun(s *session, ro *rollbackOptions, m *deploy.Manifest, rp deploy.RollbackPlan, saved *savedPlan) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	t := s.target
	rep := s.cli.newRunReport("rollback", nil)
	rep.jsonPlan = jsonPlan{Schema: jsonSchema, Command: "rollback", Target: targetJSON(t), Uploads: filesJSON(rp.Uploads), Deletes: filesJSON(rp.Deletes), Skipped: []jsonSkip{}, Includes: []jsonFile{}}
	rep.RollsBack = m.ID
	scr := s.cli.newScreen("rollback", projectMeta(s))
	defer scr.stop()
	client, conn, err := scr.connect(ctx, t, ro.trustHost)
	if err != nil {
		return rep.fail(failure(err))
	}
	defer client.Close()
	scr.spin("Reading the deploy marker")
	o, current, err := rollbackOp(ctx, s, client, ro.force, m, rp, scr.checkProgress)
	scr.stop()
	rep.MarkerChecked, rep.Marker = true, current
	status := append(connStatus(client, conn), markerPart(current, true)...)
	scr.print(scr.targetCard(s, status))
	if err != nil {
		var ee *exitError
		if errors.As(err, &ee) && ee.code == exitDrift {
			rep.Result = "drift"
		}
		return rep.done(err)
	}
	defer o.discard()
	rep.Backup = o.backupID()
	for _, it := range o.identical() {
		rep.Identical = append(rep.Identical, it.Rel)
	}
	f := &flow{scr: scr, o: o, rep: rep, verb: "Roll back", prep: "on", armed: true, force: ro.force,
		yes: ro.yes && !t.IsLive(), showDiff: ro.showDiff,
		plan: view.Plan{Title: "Rollback", Meta: []string{"undo " + m.ID}}}
	if n := len(o.identical()); n > 0 {
		f.plan.Notes = append(f.plan.Notes, view.Muted(fmt.Sprintf("%d %s already restored on the server", n, plural(n, "file is", "files are"))))
	}
	dirs := removableDirs(ctx, client, o.spec.RemoveDirs)
	for _, d := range o.spec.RemoveDirs {
		if dirs[d] {
			f.plan.Notes = append(f.plan.Notes, view.Muted("removes the folder "+d+" (created by "+m.ID+")"))
			if root := absRoot(client, t.RemoteRoot); root == d || strings.HasPrefix(root, strings.TrimSuffix(d, "/")+"/") {
				f.plan.Notes = append(f.plan.Notes, view.Warn(term.T, "remote_root of "+t.Name+" is "+t.RemoteRoot+"; change it after removing "+d))
			}
		} else if m.Kind == deploy.KindMkdir {
			f.plan.Notes = append(f.plan.Notes, view.Muted("keeps the folder "+d+": it is no longer empty"))
		}
	}
	if saved != nil {
		err := saved.apply(ctx, f)
		if o.prep.Kept() {
			markRolledBack(o, m)
		}
		return err
	}
	if m.Kind == deploy.KindMkdir && len(dirs) > 0 {
		f.extra = len(dirs)
		f.done = fmt.Sprintf("%d empty %s removed", len(dirs), plural(len(dirs), "folder"))
		f.ask = func(int, int, int64) string {
			return fmt.Sprintf("Remove %d empty %s on %s?", len(dirs), plural(len(dirs), "folder"), t.Name)
		}
		if ro.plan {
			return savePlanFor(f, "rollback", nil)
		}
		a, err := f.confirm("rollback")
		if err != nil {
			return rep.done(err)
		}
		return f.execute(ctx, a)
	}
	if len(o.uploads())+len(o.deletes()) == 0 && m.Kind == deploy.KindMark {
		f.extra, f.done = 1, "deploy marker restored"
		f.plan.Notes = append(f.plan.Notes, view.Muted(markerChange(current, rp.Marker)))
		f.ask = func(int, int, int64) string { return "Restore the previous deploy marker on " + t.Name + "?" }
		if ro.plan {
			return savePlanFor(f, "rollback", nil)
		}
		a, err := f.confirm("rollback")
		if err != nil {
			return rep.done(err)
		}
		err = f.execute(ctx, a)
		if o.prep.Kept() {
			markRolledBack(o, m)
		}
		return err
	}
	if len(o.uploads())+len(o.deletes()) == 0 {
		f.plan.Empty = "Nothing to roll back: the server already matches the state before " + m.ID + "."
		scr.print(view.PlanCard(term.T, f.card(), term.Width))
		rep.Result = "nothing"
		return rep.done(nil)
	}
	if ro.plan {
		return savePlanFor(f, "rollback", nil)
	}
	a, err := f.confirm("rollback")
	if err != nil {
		return rep.done(err)
	}
	err = f.execute(ctx, a)
	if o.prep.Kept() {
		markRolledBack(o, m)
	}
	return err
}

// markRolledBack records a completed rollback on the original backup.
func markRolledBack(o *op, m *deploy.Manifest) {
	cur, err := o.spec.Backups.Load(o.backupID())
	if err != nil || cur.State != deploy.StateDeployed {
		return
	}
	m.RolledBackBy = o.backupID()
	if err := o.spec.Backups.Save(m); err != nil {
		term.Warn("could not mark " + m.ID + " as rolled back: " + err.Error())
	}
}

func orDash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

// removableDirs reports which of the folders exist and are empty.
func removableDirs(ctx context.Context, c remote.Client, dirs []string) map[string]bool {
	out := map[string]bool{}
	for _, d := range dirs {
		if es, err := c.List(ctx, d); err == nil && len(es) == 0 {
			out[d] = true
		}
	}
	return out
}

// absRoot resolves a remote root relative to the login folder.
func absRoot(c remote.Client, root string) string {
	if !strings.HasPrefix(root, "/") {
		root = path.Join(remote.Home(c), root)
	}
	return path.Clean(root)
}
