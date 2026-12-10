package cmd

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/rasalas/hoist/internal/config"
	"github.com/rasalas/hoist/internal/gitdiff"
	"github.com/rasalas/hoist/internal/ignore"
	"github.com/rasalas/hoist/internal/meta"
	"github.com/rasalas/hoist/internal/remote"
	"github.com/rasalas/hoist/internal/snapshot"
	"github.com/rasalas/hoist/internal/term"
	"github.com/rasalas/hoist/internal/ui/format"
	"github.com/rasalas/hoist/internal/ui/view"
	"github.com/spf13/cobra"
)

var backupFlags struct {
	to        string
	excludes  []string
	full      bool
	jobs      int
	archive   bool
	list      bool
	prune     bool
	keep      int
	json      bool
	trustHost bool
}

var backupCmd = &cobra.Command{
	Use:   "backup [paths...]",
	Short: "Copy the server's files into a local snapshot",
	Long: `Copy every file below the target's remote root (or only the given paths,
relative to it) into .hoist/snapshots/<UTC time>-<target>/. A manifest.json
records the target, the time, the deploy marker on the server and, per file,
its size, modification time, permissions and SHA-256. hoist restore puts a
snapshot back.

Snapshots are incremental: a file whose size and modification time match the
previous snapshot of the target is hard-linked from there (copied when the
folder is on another volume) instead of downloaded. --full downloads
everything. FTP servers that report times only to the minute can hide a
same-size change made within that minute; use --full when that matters.

hoist's own files (.hoist/ folders, temp files of interrupted runs) are left
out, and so are symlinks. The project's ignore rules do not apply; use
--exclude (gitignore syntax, relative to the remote root) to skip folders such
as caches. Files are copied over --jobs connections in parallel.

If files fail to copy, the snapshot is kept, marked incomplete, and hoist exits
with 1. Snapshots contain the server's secrets (.env, config files): the folder
is readable by your user only and has a .gitignore that ignores everything.`,
	Example: `  hoist backup
  hoist backup --exclude /wp-content/cache/ --exclude '*.log'
  hoist backup wp-content/uploads --jobs 8
  hoist backup --archive --to ~/Backups/example
  hoist backup --list
  hoist backup --prune --keep 5`,
	RunE: runBackup,
}

func init() {
	f := backupCmd.Flags()
	f.StringVar(&backupFlags.to, "to", "", "snapshot folder (default: .hoist/snapshots in the project)")
	f.StringArrayVar(&backupFlags.excludes, "exclude", nil, "leave out paths matching this gitignore-style pattern (repeatable)")
	f.BoolVar(&backupFlags.full, "full", false, "download every file instead of reusing unchanged ones from the previous snapshot")
	f.IntVarP(&backupFlags.jobs, "jobs", "j", 4, "parallel connections")
	f.BoolVar(&backupFlags.archive, "archive", false, "store the snapshot as <id>.tar.gz")
	f.BoolVar(&backupFlags.list, "list", false, "list snapshots instead of taking one")
	f.BoolVar(&backupFlags.prune, "prune", false, "remove old snapshots of the target (with --keep)")
	f.IntVar(&backupFlags.keep, "keep", 0, "with --prune: complete snapshots to keep")
	f.BoolVar(&backupFlags.json, "json", false, "print the result as JSON (no TUI)")
	f.BoolVar(&backupFlags.trustHost, "trust-host-key", false, "accept and save an unknown SFTP host key")
	rootCmd.AddCommand(backupCmd)
}

// snapshotStore is --to/--from, or .hoist/snapshots.
func snapshotStore(p *config.Project, dir string) (snapshot.Store, error) {
	if dir == "" {
		return snapshot.Store{Dir: filepath.Join(p.Root, config.SnapshotsDir)}, nil
	}
	abs, err := filepath.Abs(expandTilde(dir))
	return snapshot.Store{Dir: abs}, err
}

func expandTilde(p string) string {
	if p == "~" || strings.HasPrefix(p, "~/") {
		if home, err := os.UserHomeDir(); err == nil {
			return filepath.Join(home, strings.TrimPrefix(p, "~"))
		}
	}
	return p
}

// remoteRels turns command-line paths into paths relative to the remote root.
func remoteRels(root string, args []string) ([]string, error) {
	var out []string
	for _, a := range args {
		if strings.HasPrefix(a, "/") {
			r, ok := remote.Rel(root, a)
			if !ok {
				return nil, fmt.Errorf("%s is outside the remote root %s", a, root)
			}
			a = r
		}
		a = path.Clean(strings.TrimPrefix(a, "./"))
		if a == "." || a == ".." || strings.HasPrefix(a, "../") {
			if a == "." && len(args) == 1 {
				return nil, nil
			}
			return nil, fmt.Errorf("%s is not a path below the remote root", a)
		}
		out = append(out, a)
	}
	return out, nil
}

// excluder matches gitignore-style patterns against paths relative to the remote root.
func excluder(patterns []string) func(rel string, isDir bool) bool {
	if len(patterns) == 0 {
		return func(string, bool) bool { return false }
	}
	m := &ignore.Matcher{}
	m.Add("/", patterns...)
	return func(rel string, isDir bool) bool { return m.Match("/"+rel, isDir) }
}

type jsonSnapshot struct {
	ID         string    `json:"id"`
	Target     string    `json:"target"`
	RemoteRoot string    `json:"remote_root"`
	CreatedAt  time.Time `json:"created_at"`
	Complete   bool      `json:"complete"`
	Archive    bool      `json:"archive"`
	Path       string    `json:"path"`
	Files      int       `json:"files"`
	Linked     int       `json:"linked"`
	Bytes      int64     `json:"bytes"`
	Paths      []string  `json:"paths"`
	Excludes   []string  `json:"excludes"`
	Base       string    `json:"base,omitempty"`
	Marker     any       `json:"marker"`
	Errors     []string  `json:"errors"`
	Skipped    []string  `json:"skipped_symlinks"`
}

func snapshotJSON(s snapshot.Store, m *snapshot.Manifest) jsonSnapshot {
	j := jsonSnapshot{ID: m.ID, Target: m.Target, RemoteRoot: m.RemoteRoot, CreatedAt: m.CreatedAt, Complete: m.Complete, Archive: m.Archive,
		Path: s.Path(m.ID), Files: len(m.Files), Bytes: m.Bytes(), Paths: orEmpty(m.Paths), Excludes: orEmpty(m.Excludes), Base: m.Base,
		Errors: orEmpty(m.Errors), Skipped: orEmpty(m.Skipped)}
	if m.Archive {
		j.Path = s.ArchivePath(m.ID)
	}
	for _, f := range m.Files {
		if f.Linked {
			j.Linked++
		}
	}
	if mk, err := meta.ParseMarker(m.Marker); err == nil {
		j.Marker = mk
	}
	return j
}

func orEmpty(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

func runBackup(cmd *cobra.Command, args []string) error {
	if backupFlags.json {
		startJSON()
	}
	p, err := loadProject()
	if err != nil {
		return err
	}
	store, err := snapshotStore(p, backupFlags.to)
	if err != nil {
		return usageErr(err)
	}
	switch {
	case backupFlags.list:
		return listSnapshots(store, flags.target)
	case backupFlags.prune:
		return pruneSnapshots(p, store)
	case backupFlags.keep != 0:
		return usagef("--keep only works with --prune")
	case backupFlags.jobs < 1 || backupFlags.jobs > 32:
		return usagef("--jobs must be between 1 and 32")
	}
	t, err := p.Target(flags.target)
	if err != nil {
		return usageErr(err)
	}
	for _, w := range p.Warnings {
		term.Warn(w)
	}
	s := &session{project: p, target: t}
	paths, err := remoteRels(t.RemoteRoot, args)
	if err != nil {
		return usageErr(err)
	}
	b := &backupRun{sess: s, store: store, paths: paths}
	return b.start()
}

// backupRun takes one snapshot.
type backupRun struct {
	sess  *session
	store snapshot.Store
	paths []string
	conn  *connector
	scr   *screen

	m     *snapshot.Manifest
	dir   string
	where string
	took  time.Duration
}

// dialer serializes extra connections through the first connector, reusing its secrets.
func (b *backupRun) dialer() func(ctx context.Context) (remote.Client, error) {
	var mu sync.Mutex
	return func(ctx context.Context) (remote.Client, error) {
		mu.Lock()
		defer mu.Unlock()
		return b.conn.dial(ctx)
	}
}

// run lists and copies; report receives progress from the collecting goroutine.
func (b *backupRun) run(ctx context.Context, c remote.Client, report func(listing bool, p snapshot.Progress)) error {
	start := time.Now()
	t := b.sess.target
	_, marker, err := meta.Store{C: c, Root: t.RemoteRoot}.ReadMarker(ctx)
	if err != nil && marker == nil {
		return err
	}
	var base *snapshot.Manifest
	if !backupFlags.full {
		all, _ := b.store.List(t.Name)
		for i := len(all) - 1; i >= 0; i-- {
			if !all[i].Archive && all[i].RemoteRoot == t.RemoteRoot {
				base = all[i]
				break
			}
		}
	}
	skip := excluder(backupFlags.excludes)
	files, links, errs := snapshot.Scan(ctx, c, t.RemoteRoot, b.paths, skip, func(n int, bytes int64) {
		report(true, snapshot.Progress{Total: n, TotalBytes: bytes})
	})
	if ctx.Err() != nil {
		return ctx.Err()
	}
	id, dir, err := b.store.Create(time.Now(), t.Name)
	if err != nil {
		return fmt.Errorf("create snapshot folder: %w", err)
	}
	b.dir, b.where = dir, dir
	b.m = &snapshot.Manifest{ID: id, Target: t.Name, RemoteRoot: t.RemoteRoot, CreatedAt: time.Now().UTC().Truncate(time.Second), HoistVersion: Version,
		Paths: b.paths, Excludes: backupFlags.excludes, Marker: marker, Skipped: links}
	for _, e := range errs {
		b.m.Errors = append(b.m.Errors, e.Error())
	}
	opt := snapshot.Options{Paths: b.paths, Skip: skip, Jobs: backupFlags.jobs, Dial: b.dialer(), Base: base,
		Progress: func(p snapshot.Progress) { report(false, p) }, Warn: b.conn.warn}
	if base != nil {
		opt.BaseDir = b.store.Path(base.ID)
	}
	report(false, snapshot.Progress{Total: len(files)})
	if err := snapshot.Take(ctx, c, dir, b.m, files, opt); err != nil {
		return fmt.Errorf("write snapshot: %w", err)
	}
	if backupFlags.archive {
		p, err := b.store.Archive(id)
		if err != nil {
			return fmt.Errorf("archive %s: %w", id, err)
		}
		b.m.Archive, b.where = true, p
	}
	b.took = time.Since(start)
	return nil
}

func (b *backupRun) linked() int {
	n := 0
	for _, f := range b.m.Files {
		if f.Linked {
			n++
		}
	}
	return n
}

func (b *backupRun) relWhere() string {
	if wd, err := os.Getwd(); err == nil {
		if r, err := filepath.Rel(wd, b.where); err == nil && !strings.HasPrefix(r, "..") {
			return r
		}
	}
	return b.where
}

// finish maps the result to output and an exit code.
func (b *backupRun) finish(ctx context.Context, err error) error {
	interrupted := ctx.Err() != nil
	result := "complete"
	switch {
	case b.m == nil && interrupted:
		result = "interrupted"
	case b.m == nil:
		result = "error"
	case !b.m.Complete && interrupted:
		result = "interrupted"
	case !b.m.Complete:
		result = "incomplete"
	}
	code := exitOK
	switch result {
	case "interrupted":
		code = exitAbort
	case "error", "incomplete":
		code = exitFailure
	}
	if jsonW != nil {
		doc := map[string]any{"schema": jsonSchema, "command": "backup", "target": targetJSON(b.sess.target), "result": result, "exit_code": code}
		if b.m != nil {
			doc["snapshot"] = snapshotJSON(b.store, b.m)
		}
		if err != nil {
			doc["error"] = err.Error()
		}
		emitJSON(doc)
	}
	if err != nil && b.m == nil {
		if interrupted {
			fmt.Fprintln(term.E, "Aborted; no snapshot was written.")
			return silentExit(exitAbort)
		}
		return failure(err)
	}
	th := term.T
	var parts []view.Part
	if err != nil {
		parts = append(parts, view.Bad(th, err.Error()))
	}
	sum := fmt.Sprintf("%d %s %s %s", len(b.m.Files), plural(len(b.m.Files), "file"), th.Glyphs.Sep, format.Size(b.m.Bytes()))
	took := "took " + format.Duration(b.took)
	if n := b.linked(); n > 0 {
		took = fmt.Sprintf("%d unchanged and linked from the previous snapshot %s %s", n, th.Glyphs.Sep, took)
	}
	parts = append(parts, view.Muted(took))
	for i, e := range b.m.Errors {
		if i == 10 {
			parts = append(parts, view.Muted(fmt.Sprintf("and %d more errors (see the manifest)", len(b.m.Errors)-10)))
			break
		}
		parts = append(parts, view.Bad(th, e))
	}
	if n := len(b.m.Skipped); n > 0 {
		parts = append(parts, view.Warn(th, fmt.Sprintf("%d %s not copied: %s", n, plural(n, "symlink was", "symlinks were"), strings.Join(b.m.Skipped, ", "))))
	}
	parts = append(parts, view.Muted("stored in "+b.relWhere()))
	if b.m.Complete {
		b.scr.message(true, "Snapshot "+b.m.ID+" "+th.Glyphs.Sep+" "+sum, parts...)
	} else {
		title := "Snapshot incomplete"
		if interrupted {
			title = "Stopped; snapshot incomplete"
		}
		b.scr.message(false, title+" "+th.Glyphs.Sep+" "+sum, parts...)
	}
	if code != exitOK {
		return silentExit(code)
	}
	return nil
}

// start connects, lists and copies with live progress.
func (b *backupRun) start() error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	t := b.sess.target
	b.scr = newScreen("backup", projectMeta(b.sess))
	scr := b.scr
	defer scr.stop()
	client, conn, err := scr.connect(ctx, t, backupFlags.trustHost)
	if err != nil {
		return b.finish(ctx, err)
	}
	b.conn = conn
	defer client.Close()
	scr.print(scr.targetCard(b.sess, connStatus(client, conn)))
	conn.warn = scr.warnNow
	th := term.T
	var mu sync.Mutex
	last := time.Now()
	listed := false
	var cur snapshot.Progress
	render := func(spin string) []string {
		mu.Lock()
		defer mu.Unlock()
		p := cur
		head := spin + " " + th.Styles.Title.Render("Copying") + "  " + th.Styles.Muted.Render(fmt.Sprintf("%d of %d files", p.Done, p.Total))
		if p.Current != "" {
			head += "  " + th.Styles.Muted.Render(th.Glyphs.Sep) + " " + p.Current
		}
		pct := 0.0
		if p.TotalBytes > 0 {
			pct = float64(p.Bytes) / float64(p.TotalBytes)
		}
		info := fmt.Sprintf("%s of %s %s %d linked", format.Size(p.Bytes), format.Size(p.TotalBytes), th.Glyphs.Sep, p.Linked)
		if p.Failed > 0 {
			info += fmt.Sprintf(" %s %d failed", th.Glyphs.Sep, p.Failed)
		}
		return []string{head, "  " + view.ProgressBar(th, pct, max(10, min(40, term.Width-40))) + "  " + th.Styles.Muted.Render(info),
			"  " + view.Hint(th, term.Width-2, "ctrl+c", "stop (the copied files are kept)")}
	}
	scr.spin("Listing server files")
	err = b.run(ctx, client, func(listing bool, p snapshot.Progress) {
		if listing {
			scr.spin(fmt.Sprintf("Listing server files  %d %s %s %s", p.Total, plural(p.Total, "file"), th.Glyphs.Sep, format.Size(p.TotalBytes)))
			return
		}
		if scr.anim {
			mu.Lock()
			cur = p
			mu.Unlock()
			if scr.live != nil {
				scr.live.Set(render)
			}
			return
		}
		if scr.quiet {
			return
		}
		if !listed {
			listed = true
			fmt.Fprintf(term.W, "found %d %s\n", p.Total, plural(p.Total, "file"))
		}
		if p.Err != nil {
			term.Fail(p.Err.Error())
		}
		if time.Since(last) > 2*time.Second || (p.Done == p.Total && p.Total > 0) {
			last = time.Now()
			fmt.Fprintf(term.W, "copied %d/%d files (%s of %s), %d linked, %d failed\n", p.Done, p.Total, format.Size(p.Bytes), format.Size(p.TotalBytes), p.Linked, p.Failed)
		}
	})
	scr.stop()
	return b.finish(ctx, err)
}

func listSnapshots(s snapshot.Store, target string) error {
	all, err := s.List(target)
	if err != nil {
		return failure(err)
	}
	if jsonW != nil {
		out := []jsonSnapshot{}
		for _, m := range all {
			out = append(out, snapshotJSON(s, m))
		}
		emitJSON(map[string]any{"schema": jsonSchema, "command": "backup", "snapshots": out})
		return nil
	}
	if len(all) == 0 {
		fmt.Fprintln(term.W, "No snapshots in "+s.Dir)
		return nil
	}
	fmt.Fprintf(term.W, "%-32s  %-12s  %-10s  %6s  %9s  %-7s  %s\n", "ID", "TARGET", "STATE", "FILES", "SIZE", "MARKER", "NOTE")
	for _, m := range all {
		state := "complete"
		if !m.Complete {
			state = "incomplete"
		}
		commit := "-"
		if mk, err := meta.ParseMarker(m.Marker); err == nil {
			commit = gitdiff.Short(mk.Commit)
		}
		var notes []string
		if m.Archive {
			notes = append(notes, "archive")
		}
		if !m.Full() {
			notes = append(notes, "paths: "+strings.Join(m.Paths, ", "))
		}
		if len(m.Excludes) > 0 {
			notes = append(notes, "excludes: "+strings.Join(m.Excludes, ", "))
		}
		fmt.Fprintf(term.W, "%-32s  %-12s  %-10s  %6d  %9s  %-7s  %s\n", m.ID, m.Target, state, len(m.Files), format.Size(m.Bytes()), commit, strings.Join(notes, "; "))
	}
	return nil
}

// pruneSnapshots keeps the newest --keep complete full snapshots of the
// target and removes every snapshot older than the oldest one kept.
func pruneSnapshots(p *config.Project, s snapshot.Store) error {
	if backupFlags.keep < 1 {
		return usagef("--prune needs --keep N (N >= 1)")
	}
	t, err := p.Target(flags.target)
	if err != nil {
		return usageErr(err)
	}
	all, err := s.List(t.Name)
	if err != nil {
		return failure(err)
	}
	kept, cut := 0, ""
	for i := len(all) - 1; i >= 0; i-- {
		if m := all[i]; m.Complete && m.Full() {
			if kept++; kept == backupFlags.keep {
				cut = m.ID
				break
			}
		}
	}
	removed := []string{}
	if cut != "" {
		for _, m := range all {
			if m.ID >= cut {
				break
			}
			if err := s.Remove(m); err != nil {
				return failure(err)
			}
			removed = append(removed, m.ID)
		}
	}
	if jsonW != nil {
		emitJSON(map[string]any{"schema": jsonSchema, "command": "backup", "target": t.Name, "removed": removed})
		return nil
	}
	for _, id := range removed {
		fmt.Fprintln(term.W, "removed "+id)
	}
	fmt.Fprintf(term.W, "Removed %d %s of %s; kept the newest %d complete ones and everything after them.\n", len(removed), plural(len(removed), "snapshot"), t.Name, backupFlags.keep)
	return nil
}
