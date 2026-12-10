package app

import (
	"context"
	"fmt"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/rasalas/hoist/internal/config"
	"github.com/rasalas/hoist/internal/ignore"
	"github.com/rasalas/hoist/internal/meta"
	"github.com/rasalas/hoist/internal/remote"
	"github.com/rasalas/hoist/internal/snapshot"
	"github.com/rasalas/hoist/internal/ui/format"
)

// BackupOptions are the flags of hoist backup.
type BackupOptions struct {
	Paths     []string
	To        string
	Excludes  []string
	Full      bool
	Jobs      int
	Archive   bool
	List      bool
	Prune     bool
	Keep      int
	TrustHost bool
	// WithRelease adds the live release's folder on a release target.
	WithRelease bool
}

// snapshotStore is --to/--from, or .hoist/snapshots.
func (a *App) snapshotStore(p *config.Project, dir string) snapshot.Store {
	if dir == "" {
		return snapshot.Store{Dir: filepath.Join(p.Root, config.SnapshotsDir)}
	}
	return snapshot.Store{Dir: a.AbsPath(dir)}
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

// Backup copies the server into a local snapshot (hoist backup).
func (a *App) Backup(ctx context.Context, o BackupOptions) error {
	p, err := a.LoadProject()
	if err != nil {
		return err
	}
	store := a.snapshotStore(p, o.To)
	switch {
	case o.List:
		return a.listSnapshots(store)
	case o.Prune:
		return a.pruneSnapshots(p, store, o.Keep)
	case o.Keep != 0:
		return Usagef("--keep only works with --prune")
	case o.Jobs < 1 || o.Jobs > 32:
		return Usagef("--jobs must be between 1 and 32")
	}
	t, err := p.Target(a.TargetName)
	if err != nil {
		return Usage(err)
	}
	a.warnings(p)
	s := &Session{Project: p, Target: t}
	paths, err := remoteRels(t.RemoteRoot, o.Paths)
	if err != nil {
		return Usage(err)
	}
	if o.WithRelease && !t.IsReleases() {
		return Usagef("--with-release only applies to release targets; target %s deploys in place", t.Name)
	}
	b := &backupRun{a: a, sess: s, o: o, store: store, paths: paths}
	return b.start(ctx)
}

// backupRun takes one snapshot.
type backupRun struct {
	a     *App
	sess  *Session
	o     BackupOptions
	store snapshot.Store
	paths []string
	conn  *connector

	m     *snapshot.Manifest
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

// run lists and copies.
func (b *backupRun) run(ctx context.Context, c remote.Client) error {
	now := b.a.RT.now
	start := now()
	t := b.sess.Target
	_, marker, err := meta.Store{C: c, Root: t.MetaRoot()}.ReadMarker(ctx)
	if err != nil && marker == nil {
		return err
	}
	release := ""
	if t.IsReleases() {
		if b.paths, release, err = b.releasePaths(ctx, c); err != nil {
			return err
		}
	}
	var base *snapshot.Manifest
	if !b.o.Full {
		all, _ := b.store.List(t.Name)
		for i := len(all) - 1; i >= 0; i-- {
			if !all[i].Archive && all[i].RemoteRoot == t.RemoteRoot {
				base = all[i]
				break
			}
		}
	}
	skip := excluder(b.o.Excludes)
	files, links, errs := snapshot.Scan(ctx, c, t.RemoteRoot, b.paths, skip, func(n int, bytes int64) {
		b.a.emit(Busy{Text: "Listing server files", Detail: []string{fmt.Sprintf("%d %s", n, plural(n, "file")), format.Size(bytes)}})
	})
	if ctx.Err() != nil {
		return ctx.Err()
	}
	id, dir, err := b.store.Create(now(), t.Name)
	if err != nil {
		return fmt.Errorf("create snapshot folder: %w", err)
	}
	b.where = dir
	b.m = &snapshot.Manifest{ID: id, Target: t.Name, RemoteRoot: t.RemoteRoot, CreatedAt: now().UTC().Truncate(time.Second), HoistVersion: b.a.RT.Version,
		Paths: b.paths, Excludes: b.o.Excludes, Marker: marker, Skipped: links, Release: release}
	for _, e := range errs {
		b.m.Errors = append(b.m.Errors, e.Error())
	}
	opt := snapshot.Options{Paths: b.paths, Skip: skip, Jobs: b.o.Jobs, Dial: b.dialer(), Base: base,
		Progress: func(p snapshot.Progress) { b.a.emit(CopyProgress{Progress: p}) }, Warn: b.conn.warn}
	if base != nil {
		opt.BaseDir = b.store.Path(base.ID)
	}
	b.a.emit(CopyProgress{Progress: snapshot.Progress{Total: len(files)}})
	if err := snapshot.Take(ctx, c, dir, b.m, files, opt); err != nil {
		return fmt.Errorf("write snapshot: %w", err)
	}
	if b.o.Archive {
		p, err := b.store.Archive(id)
		if err != nil {
			return fmt.Errorf("archive %s: %w", id, err)
		}
		b.m.Archive, b.where = true, p
	}
	b.took = now().Sub(start)
	return nil
}

// releasePaths are what a snapshot of a release target copies: the given
// paths, else shared/, plus the live release with --with-release.
func (b *backupRun) releasePaths(ctx context.Context, c remote.Client) ([]string, string, error) {
	t := b.sess.Target
	rs, err := liveRelease(ctx, c, t)
	if err != nil {
		return nil, "", releaseErr(t, err)
	}
	paths := b.paths
	if len(paths) == 0 {
		if len(t.Shared) > 0 {
			paths = append(paths, meta.SharedDir)
		}
		if b.o.WithRelease {
			if rs.Current == "" {
				return nil, "", Usagef("no release is live on %s; there is no release to copy", t.Name)
			}
			paths = append(paths, meta.ReleasesDir+"/"+rs.Current)
		}
	}
	if len(paths) == 0 {
		return nil, "", Usagef("target %s has no shared paths, so there is nothing outside the releases to copy; --with-release copies the live release", t.Name)
	}
	return paths, rs.Current, nil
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

// finish reports the result and maps it to an exit code.
func (b *backupRun) finish(ctx context.Context, err error) error {
	a := b.a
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
	code := ExitOK
	switch result {
	case "interrupted":
		code = ExitAbort
	case "error", "incomplete":
		code = ExitFailure
	}
	rep := &SnapshotReport{Target: b.sess.Target, Result: result, ExitCode: code, Store: b.store, Snapshot: b.m}
	if err != nil {
		rep.Error = err.Error()
	}
	a.emit(Report{Doc: rep})
	if err != nil && b.m == nil {
		if interrupted {
			a.emit(Fail{Lines: []string{"Aborted; no snapshot was written."}})
			return Silent(ExitAbort)
		}
		return Failure(err)
	}
	var notes []Note
	if err != nil {
		notes = append(notes, badNote(err.Error()))
	}
	sum := []string{fmt.Sprintf("%d %s", len(b.m.Files), plural(len(b.m.Files), "file")), format.Size(b.m.Bytes())}
	took := []string{"took " + format.Duration(b.took)}
	if n := b.linked(); n > 0 {
		took = append([]string{fmt.Sprintf("%d unchanged and linked from the previous snapshot", n)}, took...)
	}
	notes = append(notes, muted(took...))
	for i, e := range b.m.Errors {
		if i == 10 {
			notes = append(notes, muted(fmt.Sprintf("and %d more errors (see the manifest)", len(b.m.Errors)-10)))
			break
		}
		notes = append(notes, badNote(e))
	}
	if n := len(b.m.Skipped); n > 0 && b.sess.Target.IsReleases() {
		notes = append(notes, muted(fmt.Sprintf("%d %s not copied (a release links its shared paths)", n, plural(n, "symlink was", "symlinks were"))))
	} else if n > 0 {
		notes = append(notes, warnNote(fmt.Sprintf("%d %s not copied: %s", n, plural(n, "symlink was", "symlinks were"), strings.Join(b.m.Skipped, ", "))))
	}
	if r := b.m.Release; r != "" {
		notes = append(notes, muted("live release "+r))
	}
	notes = append(notes, muted("stored in "+a.RelPath(b.where)))
	if b.m.Complete {
		a.emit(Message{Kind: MessageOK, Title: append([]string{"Snapshot " + b.m.ID}, sum...), Notes: notes})
	} else {
		title := "Snapshot incomplete"
		if interrupted {
			title = "Stopped; snapshot incomplete"
		}
		a.emit(Message{Kind: MessageFail, Title: append([]string{title}, sum...), Notes: notes})
	}
	if code != ExitOK {
		return Silent(code)
	}
	return nil
}

// start connects, lists and copies with progress.
func (b *backupRun) start(ctx context.Context) error {
	a := b.a
	t := b.sess.Target
	a.header("backup", b.sess)
	defer a.emit(Idle{})
	c, err := a.connect(ctx, t, b.o.TrustHost)
	if err != nil {
		return b.finish(ctx, err)
	}
	b.conn = c.dialer
	defer c.Close()
	a.emit(Idle{})
	a.targetCard(b.sess, c.status())
	b.conn.warn = func(m string) { a.emit(Warn{Text: m, Now: true}) }
	a.emit(Busy{Text: "Listing server files"})
	err = b.run(ctx, c)
	a.emit(Idle{})
	return b.finish(ctx, err)
}

func (a *App) listSnapshots(s snapshot.Store) error {
	all, err := s.List(a.TargetName)
	if err != nil {
		return Failure(err)
	}
	a.emit(Report{Doc: &SnapshotList{Store: s, Snapshots: all}})
	return nil
}

// pruneSnapshots keeps the newest keep complete full snapshots of the
// target and removes every snapshot older than the oldest one kept.
func (a *App) pruneSnapshots(p *config.Project, s snapshot.Store, keep int) error {
	if keep < 1 {
		return Usagef("--prune needs --keep N (N >= 1)")
	}
	t, err := p.Target(a.TargetName)
	if err != nil {
		return Usage(err)
	}
	all, err := s.List(t.Name)
	if err != nil {
		return Failure(err)
	}
	kept, cut := 0, ""
	for i := len(all) - 1; i >= 0; i-- {
		// Release targets never snapshot the whole remote root; any complete one counts.
		if m := all[i]; m.Complete && (m.Full() || t.IsReleases()) {
			if kept++; kept == keep {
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
				return Failure(err)
			}
			removed = append(removed, m.ID)
		}
	}
	a.emit(Report{Doc: &PruneReport{Target: t.Name, Removed: removed, Keep: keep}})
	return nil
}
