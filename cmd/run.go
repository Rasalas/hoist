package cmd

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/rasalas/hoist/internal/config"
	"github.com/rasalas/hoist/internal/deploy"
	"github.com/rasalas/hoist/internal/gitdiff"
	"github.com/rasalas/hoist/internal/meta"
	"github.com/rasalas/hoist/internal/remote"
)

// op is a push or rollback against a connected server: the candidate items,
// the remote state they were checked against and the backup folder.
type op struct {
	sess      *session
	client    remote.Client
	kind      string // deploy.KindDeploy or deploy.KindRollback
	uploads   []deploy.Item
	deletes   []deploy.Item
	base      deploy.BaseFunc
	baseLabel string // e.g. "base a1b2c3d" for diff headers
	baseNote  string // why drift is not checked, if it is not

	insp      *deploy.Inspection
	identical []deploy.Item // uploads the server already has
	backups   deploy.Backups
	backupID  string
	backupDir string
	executed  bool
	marked    bool // the run wrote or removed the deploy marker
	kept      bool

	// manifest fields
	commit, baseCommit, rollsBack, snapshot string
	prevMarker                              []byte
	// marker returns what to write after a run of n uploads (nil: leave it).
	marker       func(uploads int, backupID string) []byte
	removeMarker bool
	removeDirs   []string
	mkdirs       []string       // folders to create (remote picker)
	extraDrift   []deploy.State // drift that is not tied to a file, e.g. a newer marker
}

func newOp(s *session, c remote.Client, kind string) *op {
	return &op{sess: s, client: c, kind: kind, backups: deploy.Backups{Dir: filepath.Join(s.project.Root, config.BackupsDir)}}
}

// inspect downloads the remote files the items touch into a new backup
// folder and drops uploads the server already has.
func (o *op) inspect(ctx context.Context, progress func(done, total int)) error {
	id, dir, err := o.backups.Create(time.Now(), o.sess.target.Name)
	if err != nil {
		return fmt.Errorf("create backup folder: %w", err)
	}
	o.backupID, o.backupDir = id, dir
	items := append(append([]deploy.Item{}, o.uploads...), o.deletes...)
	in, err := deploy.Inspect(ctx, o.client, o.sess.target.RemoteRoot, items, o.base, dir, progress)
	if err != nil {
		o.discard()
		return err
	}
	o.insp = in
	var ups []deploy.Item
	for _, it := range o.uploads {
		if st, _ := in.State(it.Remote); st.Same {
			o.identical = append(o.identical, it)
			if st.Saved != "" {
				_ = os.Remove(filepath.Join(dir, filepath.FromSlash(st.Saved))) // unchanged, not worth keeping
			}
			continue
		}
		ups = append(ups, it)
	}
	o.uploads = ups
	return nil
}

// drift lists the states that block the given selection.
func (o *op) drift(ups, dels []deploy.Item) []deploy.State {
	return append(o.insp.Drifted(append(append([]deploy.Item{}, ups...), dels...)), o.extraDrift...)
}

// diff shows how the server copy differs from what hoist expected there.
func (o *op) diff(st deploy.State) string {
	if !st.Exists {
		return ""
	}
	server, err := os.ReadFile(filepath.Join(o.backupDir, filepath.FromSlash(st.Saved)))
	if err != nil {
		return err.Error()
	}
	rel := st.Item.Rel
	var d string
	switch {
	case st.Base.Exists && st.Base.Content != nil:
		d, err = gitdiff.UnifiedDiff(rel+" ("+o.baseLabel+")", st.Base.Content, rel+" (server)", server)
	case st.Item.Op == deploy.Upload:
		local, rerr := os.ReadFile(st.Item.Local)
		if rerr != nil {
			return rerr.Error()
		}
		d, err = gitdiff.UnifiedDiff(rel+" (local)", local, rel+" (server)", server)
	default:
		return fmt.Sprintf("%s: server copy is %d bytes, expected %d", rel, st.Size, st.Base.Size)
	}
	if err != nil {
		return err.Error()
	}
	return d
}

// execute runs the selection. Leftovers are removed first when clean is set.
func (o *op) execute(ctx context.Context, ups, dels []deploy.Item, clean bool, on func(deploy.Event)) (deploy.Outcome, []byte) {
	o.executed = true
	t := o.sess.target
	m := &deploy.Manifest{ID: o.backupID, Kind: o.kind, Target: t.Name, RemoteRoot: t.RemoteRoot, CreatedAt: time.Now().UTC().Truncate(time.Second),
		Commit: o.commit, Base: o.baseCommit, RollsBack: o.rollsBack, Snapshot: o.snapshot, HadMarker: o.prevMarker != nil, PreviousMarker: o.prevMarker}
	job := &deploy.Job{RemoteRoot: t.RemoteRoot, Uploads: ups, Deletes: dels, Temp: t.TempFile(), Inspection: o.insp,
		BackupDir: o.backupDir, Manifest: m, RemoveMarker: o.removeMarker, RemoveDirs: o.removeDirs, Mkdirs: o.mkdirs}
	if o.marker != nil {
		job.Marker = o.marker(fromGit(ups)+fromGit(o.identical), o.backupID)
	}
	if clean {
		job.Leftovers = o.insp.Leftovers
	}
	out := deploy.Execute(ctx, o.client, job, on)
	o.marked = out.State == deploy.Complete && (job.Marker != nil || job.RemoveMarker)
	return out, job.Marker
}

// fromGit counts items that are not include-pattern files; only those decide
// whether a push deployed its whole range.
func fromGit(items []deploy.Item) int {
	n := 0
	for _, it := range items {
		if !it.Include {
			n++
		}
	}
	return n
}

// finish removes the backup unless a run changed the server.
func (o *op) finish(out *deploy.Outcome) {
	if out == nil || out.State == deploy.Unchanged {
		o.discard()
		return
	}
	o.kept = true
}

func (o *op) discard() {
	if o.backupDir != "" && !o.kept {
		_ = os.RemoveAll(o.backupDir)
	}
}

// exitCode maps an outcome to the documented exit codes.
func exitCode(out deploy.Outcome, cancelled bool) int {
	switch out.State {
	case deploy.Complete:
		return exitOK
	case deploy.Inconsistent:
		return exitInconsistent
	case deploy.Unchanged:
		if cancelled && out.Stage == deploy.StageUpload && failedCount(out) == 0 {
			return exitAbort
		}
	}
	return exitFailure
}

func failedCount(out deploy.Outcome) int {
	n := 0
	for _, r := range out.Results {
		if r.Status == deploy.Failed {
			n++
		}
	}
	return n
}

// mkdirOp prepares creating a folder: a backup folder whose manifest records
// the new levels, so hoist rollback removes them while they are empty.
func mkdirOp(ctx context.Context, s *session, c remote.Client, dir string) (*op, error) {
	o := newOp(s, c, deploy.KindMkdir)
	in, err := deploy.InspectDirs(ctx, c, []string{dir})
	if err != nil {
		return nil, err
	}
	if len(in.NewDirs) == 0 {
		return nil, fmt.Errorf("%s already exists", dir)
	}
	id, bdir, err := o.backups.Create(time.Now(), s.target.Name)
	if err != nil {
		return nil, fmt.Errorf("create backup folder: %w", err)
	}
	o.backupID, o.backupDir, o.insp, o.mkdirs = id, bdir, in, []string{dir}
	if _, raw, err := (meta.Store{C: c, Root: s.target.RemoteRoot}).ReadMarker(ctx); err == nil || raw != nil {
		o.prevMarker = raw
	}
	return o, nil
}

// createFolder creates dir on the server through the deploy engine.
func createFolder(ctx context.Context, s *session, c remote.Client, dir string) (string, error) {
	o, err := mkdirOp(ctx, s, c, dir)
	if err != nil {
		return "", err
	}
	out, _ := o.execute(ctx, nil, nil, false, nil)
	o.finish(&out)
	if out.State != deploy.Complete {
		return "", fmt.Errorf("create %s: %v", dir, out.Err)
	}
	return o.backupID, nil
}
