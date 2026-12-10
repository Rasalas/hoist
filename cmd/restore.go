package cmd

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"github.com/rasalas/hoist/internal/app"
	"github.com/rasalas/hoist/internal/deploy"
	"github.com/rasalas/hoist/internal/gitdiff"
	"github.com/rasalas/hoist/internal/meta"
	"github.com/rasalas/hoist/internal/remote"
	"github.com/rasalas/hoist/internal/snapshot"
	"github.com/rasalas/hoist/internal/term"
	"github.com/rasalas/hoist/internal/ui/view"
	"github.com/spf13/cobra"
)

type restoreOptions struct {
	from        string
	excludes    []string
	delete      bool
	fast        bool
	dryRun      bool
	yes         bool
	confirmHost string
	trustHost   bool
	json        bool
	plan        bool
	apply       string
}

func newRestoreCmd(c *cli) *cobra.Command {
	o := &restoreOptions{}
	cmd := &cobra.Command{
		Use:   "restore [snapshot-id] [paths...]",
		Short: "Put the server back to a snapshot taken with hoist backup",
		Long: `Upload the files of a snapshot that are missing on the server or differ
from it. Without an id, hoist uses the newest complete snapshot of the target.
Paths (relative to the remote root) limit the restore to those files or
folders.

hoist compares sizes first and then the content of equal-sized files (--fast
compares sizes only). With --delete, server files that are not in the snapshot
become delete candidates; --exclude patterns, the snapshot's own excludes and
.hoist/ are never deleted.

The restore runs like a push: review, confirmation (without a terminal, LIVE
targets need --plan and --apply), a backup of every server file it replaces or deletes,
and the two-phase upload, so hoist rollback undoes it. A full restore (no paths,
no --exclude, every file selected) also puts back the deploy marker the server
had when the snapshot was taken, or removes it if there was none; a partial
restore leaves the marker alone.

--dry-run connects to compare the snapshot with the server, but changes
nothing. Snapshots stored with --archive are unpacked into a temporary folder
first.`,
		Example: `  hoist restore --dry-run
  hoist restore
  hoist restore 20261210T093000Z-production wp-content/themes
  hoist restore --plan && hoist restore --apply 3f9c2a1b
  hoist restore --delete -t staging --yes
  hoist restore --json --yes -t staging`,
		RunE: func(cmd *cobra.Command, args []string) error { return c.runRestore(cmd, args, o) },
	}
	f := cmd.Flags()
	f.StringVar(&o.from, "from", "", "snapshot folder (default: .hoist/snapshots in the project)")
	f.StringArrayVar(&o.excludes, "exclude", nil, "leave paths matching this gitignore-style pattern alone (repeatable)")
	f.BoolVar(&o.delete, "delete", false, "also delete server files that are not in the snapshot")
	f.BoolVar(&o.fast, "fast", false, "compare by size only")
	f.BoolVarP(&o.dryRun, "dry-run", "n", false, "compare and show the plan without changing anything (connects)")
	f.BoolVarP(&o.yes, "yes", "y", false, "skip the confirmation for staging/dev targets")
	f.StringVar(&o.confirmHost, "confirm-host", "", "removed; use --plan and --apply")
	_ = f.MarkHidden("confirm-host")
	f.BoolVar(&o.trustHost, "trust-host-key", false, "accept and save an unknown SFTP host key")
	f.BoolVar(&o.json, "json", false, "print the result as JSON (no prompts, no TUI)")
	addPlanApplyFlags(cmd, &o.plan, &o.apply)
	return cmd
}

// restoreRun compares one snapshot with the server and puts it back.
type restoreRun struct {
	sess  *session
	opts  *restoreOptions
	args  []string // path arguments, saved with --plan
	m     *snapshot.Manifest
	dir   string // folder with files/
	paths []string

	o       *op
	current *meta.Marker
}

func inScope(rel string, paths []string) bool {
	if len(paths) == 0 {
		return true
	}
	for _, p := range paths {
		if rel == p || strings.HasPrefix(rel, p+"/") {
			return true
		}
	}
	return false
}

func (c *cli) runRestore(cmd *cobra.Command, args []string, o *restoreOptions) error {
	if err := confirmHostRemoved("restore", o.confirmHost); err != nil {
		return err
	}
	if o.json {
		c.startJSON()
	}
	p, err := c.loadProject()
	if err != nil {
		return err
	}
	var saved *savedPlan
	if o.apply != "" {
		if err := applyConflicts(cmd, args, "from"); err != nil {
			return err
		}
		if saved, err = c.loadPlan(p.Root, o.apply, "restore"); err != nil {
			return err
		}
		args = append([]string{saved.Snapshot}, saved.Options.Paths...)
		o.excludes, o.delete, o.fast = saved.Options.Excludes, saved.Armed, saved.Options.Fast
	}
	store, err := c.snapshotStore(p, o.from)
	if err != nil {
		return usageErr(err)
	}
	var m *snapshot.Manifest
	if len(args) > 0 {
		if mm, err := store.Load(args[0]); err == nil {
			m, args = mm, args[1:]
		}
	}
	name := c.flags.target
	if m != nil {
		if name != "" && name != m.Target {
			return usagef("snapshot %s belongs to target %q, not %q", m.ID, m.Target, name)
		}
		name = m.Target
	}
	t, err := p.Target(name)
	if err != nil {
		return usageErr(err)
	}
	if m == nil {
		if m, err = store.Latest(t.Name, t.RemoteRoot, true); err != nil {
			return failure(err)
		}
		if m == nil {
			return usagef("no complete snapshot of %q in %s; take one with hoist backup (or name an incomplete one)", t.Name, store.Dir)
		}
	}
	if m.RemoteRoot != t.RemoteRoot {
		return usagef("snapshot %s was taken from %s, but target %s now points at %s", m.ID, m.RemoteRoot, t.Name, t.RemoteRoot)
	}
	paths, err := remoteRels(t.RemoteRoot, args)
	if err != nil {
		return usageErr(err)
	}
	for _, rp := range paths {
		if !inScope(rp, m.Paths) {
			return usagef("%s is not part of snapshot %s (it covers %s)", rp, m.ID, strings.Join(m.Paths, ", "))
		}
	}
	if !m.Complete {
		if o.delete {
			return usagef("snapshot %s is incomplete; --delete would remove files it failed to copy", m.ID)
		}
		term.Warn(fmt.Sprintf("snapshot %s is incomplete: files that failed to copy are not restored", m.ID))
	}
	if saved != nil {
		if err := saved.checkTarget(t); err != nil {
			return err
		}
	}
	for _, w := range p.Warnings {
		term.Warn(w)
	}
	strategy, err := app.StrategyFor(t)
	if err != nil {
		return usageErr(err)
	}
	r := &restoreRun{sess: &session{cli: c, project: p, target: t, strategy: strategy}, opts: o, args: args, m: m, dir: store.Path(m.ID), paths: paths}
	if m.Archive {
		if r.dir, err = store.Extract(m.ID); err != nil {
			return failure(err)
		}
		defer os.RemoveAll(r.dir)
	}
	if saved == nil && !o.dryRun {
		if err := c.confirmable("restore", t.IsLive(), o.yes, o.plan); err != nil {
			return err
		}
	}
	return r.run(saved)
}

// prepare compares the snapshot with the server; unless dry, it also backs
// up the server files the restore would change.
func (r *restoreRun) prepare(ctx context.Context, c remote.Client, dry bool, progress func(string)) error {
	t := r.sess.target
	skip := excluder(append(append([]string{}, r.m.Excludes...), r.opts.excludes...))
	var wants []deploy.Want
	locals := map[string]string{}
	for _, f := range r.m.Files {
		if !inScope(f.Path, r.paths) || skip(f.Path, false) {
			continue
		}
		local := f.Local(r.dir)
		locals[f.Path] = local
		wants = append(wants, deploy.Want{Rel: f.Path, Remote: remote.Join(t.RemoteRoot, f.Path), Size: f.Size,
			Content: func() ([]byte, error) { return os.ReadFile(local) }})
	}
	checks, err := deploy.Verify(ctx, c, wants, r.opts.fast, func(done, total int) {
		progress(fmt.Sprintf("Comparing with the server  %d of %d", done, total))
	})
	if err != nil {
		return err
	}
	run := newOp(r.sess, c, deploy.KindRestore)
	for _, ch := range checks {
		kind := gitdiff.Modified
		switch ch.Status {
		case deploy.VerifyOK:
			continue
		case deploy.VerifyMissing:
			kind = gitdiff.Added
		}
		run.spec.Uploads = append(run.spec.Uploads, deploy.Item{Op: deploy.Upload, Kind: kind, Rel: ch.Rel, Local: locals[ch.Rel], Remote: ch.Remote, Size: ch.LocalSize})
	}
	if r.opts.delete {
		scope := r.paths
		if len(scope) == 0 {
			scope = r.m.Paths
		}
		progress("Listing server files " + term.T.Glyphs.Ellipsis)
		files, _, errs := snapshot.Scan(ctx, c, t.RemoteRoot, scope, skip, nil)
		for _, e := range errs {
			if !errors.Is(e, fs.ErrNotExist) {
				return e
			}
		}
		for _, e := range files {
			if _, ok := r.m.File(e.Rel); !ok {
				run.spec.Deletes = append(run.spec.Deletes, deploy.Item{Op: deploy.Delete, Kind: gitdiff.Deleted, Rel: e.Rel, Remote: e.Path})
			}
		}
	}
	cur, raw, err := meta.Store{C: c, Root: t.RemoteRoot}.ReadMarker(ctx)
	if err != nil && raw == nil {
		return err
	}
	r.current, run.spec.PrevMarker, run.spec.Snapshot = cur, raw, r.m.ID
	if mk, err := meta.ParseMarker(r.m.Marker); err == nil {
		run.spec.Commit = mk.Commit
	}
	run.spec.Marker = r.marker
	r.o = run
	if dry || len(run.spec.Uploads)+len(run.spec.Deletes) == 0 {
		return nil
	}
	return run.inspect(ctx, func(done, total int) {
		progress(fmt.Sprintf("Backing up and checking server files  %d of %d", done, total))
	})
}

func (r *restoreRun) hasMarker() bool {
	return len(r.m.Marker) > 0 && string(r.m.Marker) != "null"
}

// marker decides what a run does to the deploy marker: only a full
// restore puts back the snapshot's marker (or removes the current one).
func (r *restoreRun) marker(in deploy.MarkerInput) ([]byte, bool) {
	prev := r.o.spec.PrevMarker
	full := len(r.paths) == 0 && r.m.Full() && len(r.opts.excludes) == 0 && len(in.Uploads) == len(in.Planned)
	if !full || sameJSON(prev, r.m.Marker) {
		return nil, false
	}
	if !r.hasMarker() {
		return nil, prev != nil
	}
	// The manifest re-indents the marker; write it in deployed.json's own layout.
	var c, mk bytes.Buffer
	if json.Compact(&c, r.m.Marker) != nil || json.Indent(&mk, c.Bytes(), "", "  ") != nil {
		mk.Reset()
		mk.Write(r.m.Marker)
	}
	mk.WriteByte('\n')
	return mk.Bytes(), false
}

func (r *restoreRun) markerNote() string {
	if len(r.paths) > 0 || !r.m.Full() || len(r.opts.excludes) > 0 {
		return "partial restore: the deploy marker stays as it is"
	}
	if sameJSON(r.o.spec.PrevMarker, r.m.Marker) {
		return ""
	}
	if r.hasMarker() {
		if mk, err := meta.ParseMarker(r.m.Marker); err == nil {
			return "the deploy marker goes back to commit " + gitdiff.Short(mk.Commit) + " (as in the snapshot)"
		}
		return "the deploy marker goes back to the snapshot's"
	}
	return "the snapshot had no deploy marker, so the current one is removed"
}

func (r *restoreRun) report() *runReport {
	t := r.sess.target
	rep := r.sess.cli.newRunReport("restore", nil)
	rep.jsonPlan = jsonPlan{Schema: jsonSchema, Command: "restore", Target: targetJSON(t), Uploads: []jsonFile{}, Deletes: []jsonFile{}, Skipped: []jsonSkip{}, Includes: []jsonFile{}}
	rep.Snapshot = r.m.ID
	return rep
}

func (r *restoreRun) run(saved *savedPlan) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	t := r.sess.target
	rep := r.report()
	meta := projectMeta(r.sess)
	dry := r.opts.dryRun
	if dry {
		meta += " " + term.T.Glyphs.Sep + " dry run"
	}
	scr := r.sess.cli.newScreen("restore", meta)
	defer scr.stop()
	client, conn, err := scr.connect(ctx, t, r.opts.trustHost)
	if err != nil {
		return rep.fail(failure(err))
	}
	defer client.Close()
	err = r.prepare(ctx, client, dry, scr.spin)
	scr.stop()
	status := connStatus(client, conn)
	if err == nil {
		status = append(status, markerPart(r.current, true)...)
	}
	scr.print(scr.targetCard(r.sess, status))
	if err != nil {
		if r.o != nil {
			r.o.discard()
		}
		return rep.fail(failure(err))
	}
	o := r.o
	defer o.discard()
	rep.Uploads, rep.Deletes = filesJSON(o.uploads()), filesJSON(o.deletes())
	rep.MarkerChecked, rep.Marker, rep.Backup = true, r.current, o.backupID()
	for _, it := range o.identical() {
		rep.Identical = append(rep.Identical, it.Rel)
	}
	// Deletes exist only with --delete, which arms them (ADR 017).
	f := &flow{scr: scr, o: o, rep: rep, verb: "Restore", prep: "on", armed: r.opts.delete, yes: r.opts.yes && !t.IsLive(),
		plan: view.Plan{Title: "Restore", Meta: []string{"snapshot " + r.m.ID}}}
	if n := r.markerNote(); n != "" {
		f.plan.Notes = append(f.plan.Notes, view.Muted(n))
	}
	if !r.m.Complete {
		f.plan.Notes = append(f.plan.Notes, view.Warn(term.T, "snapshot "+r.m.ID+" is incomplete: files that failed to copy are not restored"))
	}
	if saved != nil {
		return saved.apply(ctx, f)
	}
	if len(o.uploads())+len(o.deletes()) == 0 {
		f.plan.Empty = "Nothing to restore: the server already matches snapshot " + r.m.ID + "."
		scr.print(view.PlanCard(term.T, f.card(), term.Width))
		rep.Result = "nothing"
		return rep.done(nil)
	}
	if dry {
		f.prepare()
		scr.print(view.PlanCard(term.T, f.card(), term.Width))
		fmt.Fprintln(term.W, term.T.Styles.Muted.Render("Dry run: nothing was changed."))
		rep.Result = "dry-run"
		return rep.done(nil)
	}
	if r.opts.plan {
		f.planOpts = &planOptions{Paths: r.args, Excludes: r.opts.excludes, Fast: r.opts.fast}
		return savePlanFor(f, "restore", nil)
	}
	a, err := f.confirm("restore")
	if err != nil {
		return rep.done(err)
	}
	return f.execute(ctx, a)
}
