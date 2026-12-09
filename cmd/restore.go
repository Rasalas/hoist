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

	"github.com/rasalas/hoist/internal/deploy"
	"github.com/rasalas/hoist/internal/gitdiff"
	"github.com/rasalas/hoist/internal/remote"
	"github.com/rasalas/hoist/internal/snapshot"
	"github.com/rasalas/hoist/internal/term"
	"github.com/rasalas/hoist/internal/ui/format"
	"github.com/rasalas/hoist/internal/ui/tui"
	"github.com/spf13/cobra"
)

var restoreFlags struct {
	from        string
	excludes    []string
	delete      bool
	fast        bool
	dryRun      bool
	yes         bool
	confirmHost string
	trustHost   bool
	json        bool
}

var restoreCmd = &cobra.Command{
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

The restore runs like a push: review, confirmation (LIVE targets need the host
name or --confirm-host), a backup of every server file it replaces or deletes,
and the two-phase upload, so hoist rollback undoes it. A full restore (no paths,
no --exclude, every file selected) also puts back the deploy marker the server
had when the snapshot was taken, or removes it if there was none; a partial
restore leaves the marker alone.

--dry-run connects to compare the snapshot with the server, but changes
nothing. Snapshots stored with --archive are unpacked into a temporary folder
first.`,
	Example: `  hoist restore --dry-run
  hoist restore
  hoist restore 20261210T093000Z-production wp-content/themes --confirm-host www.example.com
  hoist restore --delete -t staging --yes
  hoist restore --json --yes -t staging`,
	RunE: runRestore,
}

func init() {
	f := restoreCmd.Flags()
	f.StringVar(&restoreFlags.from, "from", "", "snapshot folder (default: .hoist/snapshots in the project)")
	f.StringArrayVar(&restoreFlags.excludes, "exclude", nil, "leave paths matching this gitignore-style pattern alone (repeatable)")
	f.BoolVar(&restoreFlags.delete, "delete", false, "also delete server files that are not in the snapshot")
	f.BoolVar(&restoreFlags.fast, "fast", false, "compare by size only")
	f.BoolVarP(&restoreFlags.dryRun, "dry-run", "n", false, "compare and show the plan without changing anything (connects)")
	f.BoolVarP(&restoreFlags.yes, "yes", "y", false, "skip the confirmation for staging/dev targets")
	f.StringVar(&restoreFlags.confirmHost, "confirm-host", "", "confirm a LIVE target by its host name, skipping the prompt")
	f.BoolVar(&restoreFlags.trustHost, "trust-host-key", false, "accept and save an unknown SFTP host key")
	f.BoolVar(&restoreFlags.json, "json", false, "print the result as JSON (no prompts, no TUI)")
	rootCmd.AddCommand(restoreCmd)
}

// restoreRun compares one snapshot with the server and puts it back.
type restoreRun struct {
	sess  *session
	m     *snapshot.Manifest
	dir   string // folder with files/
	paths []string

	o       *op
	current *deploy.Marker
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

func runRestore(cmd *cobra.Command, args []string) error {
	if restoreFlags.json {
		startJSON()
	}
	p, err := loadProject()
	if err != nil {
		return err
	}
	store, err := snapshotStore(p, restoreFlags.from)
	if err != nil {
		return usageErr(err)
	}
	var m *snapshot.Manifest
	if len(args) > 0 {
		if mm, err := store.Load(args[0]); err == nil {
			m, args = mm, args[1:]
		}
	}
	name := flags.target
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
		if restoreFlags.delete {
			return usagef("snapshot %s is incomplete; --delete would remove files it failed to copy", m.ID)
		}
		term.Warn(fmt.Sprintf("snapshot %s is incomplete: files that failed to copy are not restored", m.ID))
	}
	if restoreFlags.confirmHost != "" && !hostMatches(restoreFlags.confirmHost, t.Host) {
		return usagef("--confirm-host %q does not match the target host", restoreFlags.confirmHost)
	}
	for _, w := range p.Warnings {
		term.Warn(w)
	}
	r := &restoreRun{sess: &session{project: p, target: t}, m: m, dir: store.Path(m.ID), paths: paths}
	if m.Archive {
		if r.dir, err = store.Extract(m.ID); err != nil {
			return failure(err)
		}
		defer os.RemoveAll(r.dir)
	}
	preconfirmed := restoreFlags.confirmHost != "" || (restoreFlags.yes && !t.IsLive())
	switch {
	case restoreFlags.dryRun:
		return r.plain(true)
	case ui.interactive && !preconfirmed:
		return r.tui()
	case !preconfirmed && !ui.stdinTTY:
		return refuseUnconfirmed("restore", t.IsLive(), t.Host, restoreFlags.yes)
	}
	return r.plain(preconfirmed)
}

// prepare compares the snapshot with the server; unless dry, it also backs
// up the server files the restore would change.
func (r *restoreRun) prepare(ctx context.Context, c remote.Client, dry bool, progress func(string)) error {
	t := r.sess.target
	skip := excluder(append(append([]string{}, r.m.Excludes...), restoreFlags.excludes...))
	var wants []deploy.Want
	locals := map[string]string{}
	for _, f := range r.m.Files {
		if !inScope(f.Path, r.paths) || skip(f.Path, false) {
			continue
		}
		local := snapshot.FilePath(r.dir, f.Path)
		locals[f.Path] = local
		wants = append(wants, deploy.Want{Rel: f.Path, Remote: remote.Join(t.RemoteRoot, f.Path), Size: f.Size,
			Content: func() ([]byte, error) { return os.ReadFile(local) }})
	}
	checks, err := deploy.Verify(ctx, c, wants, restoreFlags.fast, func(done, total int) {
		progress(fmt.Sprintf("Comparing with the server: %d of %d", done, total))
	})
	if err != nil {
		return err
	}
	o := newOp(r.sess, c, deploy.KindRestore)
	for _, ch := range checks {
		kind := gitdiff.Modified
		switch ch.Status {
		case deploy.VerifyOK:
			continue
		case deploy.VerifyMissing:
			kind = gitdiff.Added
		}
		o.uploads = append(o.uploads, deploy.Item{Op: deploy.Upload, Kind: kind, Rel: ch.Rel, Local: locals[ch.Rel], Remote: ch.Remote, Size: ch.LocalSize})
	}
	if restoreFlags.delete {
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
				o.deletes = append(o.deletes, deploy.Item{Op: deploy.Delete, Kind: gitdiff.Deleted, Rel: e.Rel, Remote: e.Path})
			}
		}
	}
	cur, raw, err := deploy.ReadMarker(c, t.RemoteRoot)
	if err != nil && raw == nil {
		return err
	}
	r.current, o.prevMarker, o.snapshot = cur, raw, r.m.ID
	if mk, err := deploy.ParseMarker(r.m.Marker); err == nil {
		o.commit = mk.Commit
	}
	r.o = o
	if dry || len(o.uploads)+len(o.deletes) == 0 {
		return nil
	}
	return o.inspect(ctx, func(done, total int) {
		progress(fmt.Sprintf("Backing up server files: %d of %d", done, total))
	})
}

func (r *restoreRun) hasMarker() bool {
	return len(r.m.Marker) > 0 && string(r.m.Marker) != "null"
}

// setMarker decides what a run of ups does to the deploy marker: only a full
// restore puts back the snapshot's marker (or removes the current one).
func (r *restoreRun) setMarker(ups []deploy.Item) {
	o := r.o
	o.marker, o.removeMarker = nil, false
	full := len(r.paths) == 0 && r.m.Full() && len(restoreFlags.excludes) == 0 && len(ups) == len(o.uploads)
	if !full || sameJSON(o.prevMarker, r.m.Marker) {
		return
	}
	if r.hasMarker() {
		// The manifest re-indents the marker; write it in deployed.json's own layout.
		var c, mk bytes.Buffer
		if json.Compact(&c, r.m.Marker) != nil || json.Indent(&mk, c.Bytes(), "", "  ") != nil {
			mk.Reset()
			mk.Write(r.m.Marker)
		}
		mk.WriteByte('\n')
		o.marker = func(int, string) []byte { return mk.Bytes() }
	} else if o.prevMarker != nil {
		o.removeMarker = true
	}
}

func (r *restoreRun) markerNote() string {
	if len(r.paths) > 0 || !r.m.Full() || len(restoreFlags.excludes) > 0 {
		return "partial restore: the deploy marker stays as it is"
	}
	if sameJSON(r.o.prevMarker, r.m.Marker) {
		return ""
	}
	if r.hasMarker() {
		if mk, err := deploy.ParseMarker(r.m.Marker); err == nil {
			return "the deploy marker goes back to commit " + gitdiff.Short(mk.Commit) + " (as in the snapshot)"
		}
		return "the deploy marker goes back to the snapshot's"
	}
	return "the snapshot had no deploy marker, so the current one is removed"
}

func (r *restoreRun) printHeader() {
	st := term.T.Styles
	t := r.sess.target
	badge := envLabel(t)
	if !term.T.Plain {
		badge = st.BadgeStaging.Render(badge)
		if t.IsLive() {
			badge = st.BadgeLive.Render(envLabel(t))
		}
	}
	label := func(x string) string { return st.TextMuted.Render(fmt.Sprintf("%-9s", x)) }
	fmt.Fprintln(term.W, st.AppTitle.Render("hoist restore"))
	fmt.Fprintf(term.W, "%s %s  %s\n", label("target:"), badge, t.URL())
	fmt.Fprintf(term.W, "%s %s (%d %s, %s)\n", label("snapshot:"), r.m.ID, len(r.m.Files), plural(len(r.m.Files), "file"), format.Size(r.m.Bytes()))
	if r.current != nil {
		fmt.Fprintf(term.W, "%s %s, %s\n", label("deployed:"), gitdiff.Short(r.current.Commit), markerSummary(r.current))
	}
	fmt.Fprintln(term.W)
}

func (r *restoreRun) report() *runReport {
	t := r.sess.target
	rep := newRunReport("restore", nil)
	rep.jsonPlan = jsonPlan{Schema: jsonSchema, Command: "restore", Target: targetJSON(t), Uploads: []jsonFile{}, Deletes: []jsonFile{}, Skipped: []jsonSkip{}, Includes: []jsonFile{}}
	rep.Snapshot = r.m.ID
	return rep
}

func (r *restoreRun) plain(preconfirmed bool) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	t := r.sess.target
	rep := r.report()
	client, err := newConnector(t, restoreFlags.trustHost).dial(ctx)
	if err != nil {
		return rep.fail(failure(err))
	}
	defer client.Close()
	dry := restoreFlags.dryRun
	if err := r.prepare(ctx, client, dry, func(string) {}); err != nil {
		if r.o != nil {
			r.o.discard()
		}
		return rep.fail(failure(err))
	}
	o := r.o
	defer o.discard()
	rep.Uploads, rep.Deletes = filesJSON(o.uploads), filesJSON(o.deletes)
	rep.MarkerChecked, rep.Marker, rep.Backup = true, r.current, o.backupID
	r.printHeader()
	printPlan(deploy.Plan{Uploads: o.uploads, Deletes: o.deletes}, restoreFlags.delete)
	for _, it := range o.identical {
		rep.Identical = append(rep.Identical, it.Rel)
	}
	if len(o.uploads)+len(o.deletes) == 0 {
		fmt.Fprintln(term.W, "Nothing to restore: the server already matches snapshot "+r.m.ID+".")
		rep.Result = "nothing"
		return rep.done(nil)
	}
	r.setMarker(o.uploads)
	if n := r.markerNote(); n != "" {
		term.Info(n)
	}
	if dry {
		fmt.Fprintln(term.W, "Dry run: nothing was changed.")
		rep.Result = "dry-run"
		return rep.done(nil)
	}
	if !preconfirmed {
		if err := confirmPlain(t.IsLive(), t.Host, "restore"); err != nil {
			return rep.done(err)
		}
	}
	return executePlain(ctx, o, o.uploads, o.deletes, false, rep)
}

func (r *restoreRun) tui() error {
	t := r.sess.target
	info := targetInfo(r.sess)
	info.Extra = "snapshot: " + r.m.ID
	in := tui.PushInput{
		Theme: term.T, Target: info, Title: "restore", Verb: "Restore", DeletesArmed: true, DeleteTitle: "NOT IN THE SNAPSHOT",
		Temp: t.TempFile(), Connect: tuiConnect(t, restoreFlags.trustHost, false),
		Prepare: func(ctx context.Context, c remote.Client, progress func(string)) (*tui.Review, error) {
			if err := r.prepare(ctx, c, false, progress); err != nil {
				return nil, err
			}
			rv := reviewOf(r.o, r.o.uploads, r.o.deletes)
			rv.RangeLabel = "snapshot " + r.m.ID
			if n := r.markerNote(); n != "" {
				rv.Notices = append(rv.Notices, n)
			}
			if len(r.o.uploads)+len(r.o.deletes) == 0 {
				rv.Empty = "Nothing to restore: the server already matches snapshot " + r.m.ID + "."
			}
			return rv, nil
		},
		Execute: func(ctx context.Context, c remote.Client, ups, dels []deploy.Item, clean bool, on func(deploy.Event)) deploy.Outcome {
			r.setMarker(ups)
			out, _ := r.o.execute(ctx, ups, dels, clean, on)
			return out
		},
	}
	res, err := tui.RunPush(in)
	if res.Client != nil {
		defer res.Client.Close()
	}
	return finishTUI(res, err, r.o, "restore")
}
