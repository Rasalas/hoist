package app

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/rasalas/hoist/internal/config"
	"github.com/rasalas/hoist/internal/deploy"
	"github.com/rasalas/hoist/internal/eol"
	"github.com/rasalas/hoist/internal/gitdiff"
	"github.com/rasalas/hoist/internal/meta"
	"github.com/rasalas/hoist/internal/remote"
)

// op is one run against a connected server: the spec handed to the gate
// and, once inspected, the prepared run (ADR 024).
type op struct {
	sess      *Session
	client    remote.Client
	spec      deploy.Spec
	prep      *deploy.Prepared
	baseLabel string          // e.g. "base a1b2c3d" for diff headers
	baseNote  string          // why drift is not checked, if it is not
	marked    bool            // the run wrote or removed the deploy marker
	tasks     *ReleaseInfo    // the tasks of a file-phase run, for the plan card
	kept      map[string]bool // uploads that replace the server's change (hoist pull --ours)
	agent     bool            // a task runs through the temporary PHP agent (ADR 052)
}

// newOp starts a run; the deploy lock, if held, renews between its steps.
func (a *App) newOp(s *Session, c remote.Client, kind string) *op {
	t := s.Target
	return &op{sess: s, client: c, spec: deploy.Spec{Strategy: s.Strategy, Kind: kind, Target: t.Name, Live: t.IsLive(), RemoteRoot: t.RemoteRoot, Temp: t.TempFile(),
		Backups: deploy.Backups{Dir: filepath.Join(s.Project.Root, config.BackupsDir)}, Between: a.held.between(), RetryDelays: a.RT.RetryDelays}}
}

// inspect backs up the remote files the candidates touch into a new backup
// folder and drops uploads the server already has.
func (o *op) inspect(ctx context.Context, progress func(done, total int)) error {
	between := o.spec.Between
	prep, err := deploy.Prepare(ctx, o.client, o.spec, func(done, total int) {
		if between != nil {
			between(ctx)
		}
		if progress != nil {
			progress(done, total)
		}
	})
	if err != nil {
		return err
	}
	o.prep = prep
	return nil
}

// uploads are the prepared uploads, or the candidates before an inspection (dry runs).
func (o *op) uploads() []deploy.Item {
	if o.prep == nil {
		return o.spec.Uploads
	}
	return o.prep.Uploads()
}

func (o *op) deletes() []deploy.Item {
	if o.prep == nil {
		return o.spec.Deletes
	}
	return o.prep.Deletes()
}

func (o *op) identical() []deploy.Item {
	if o.prep == nil {
		return nil
	}
	return o.prep.Identical()
}

func (o *op) backupID() string {
	if o.prep == nil {
		return ""
	}
	return o.prep.BackupID()
}

func (o *op) backupDir() string {
	if o.prep == nil {
		return ""
	}
	return o.prep.BackupDir()
}

// relBackup is the backup folder relative to the project.
func (o *op) relBackup() string {
	d := o.backupDir()
	if r, err := filepath.Rel(o.sess.Project.Root, d); err == nil && !strings.HasPrefix(r, "..") {
		return filepath.ToSlash(r)
	}
	return d
}

// discard drops the backup unless a run changed the server.
// relDir is a remote folder relative to the remote root, as plans show paths.
func (o *op) relDir(d string) string {
	if rel, ok := remote.Rel(o.sess.Target.RemoteRoot, d); ok {
		return rel
	}
	return d
}

func (o *op) discard() {
	if o.prep != nil {
		o.prep.Discard()
	}
}

// state is what Inspect found for an item (nothing before an inspection).
func (o *op) state(it deploy.Item) deploy.State {
	if o.prep == nil {
		return deploy.State{}
	}
	return o.prep.State(it)
}

// conflicts are the uploads with unresolved conflict markers (ADR 058).
func (o *op) conflicts() []deploy.ConflictFile {
	if o.prep == nil {
		return nil
	}
	return o.prep.Conflicts(o.prep.Uploads())
}

// serverCopy reads the backed-up server version of an item (nil when absent).
func (o *op) serverCopy(it deploy.Item) ([]byte, bool) {
	st := o.state(it)
	if !st.Exists || st.Saved == "" {
		return nil, false
	}
	b, err := os.ReadFile(filepath.Join(o.backupDir(), filepath.FromSlash(st.Saved)))
	return b, err == nil
}

// maxCountSize keeps line counting away from large files.
const maxCountSize = 4 << 20

// planFile describes what an item changes on the server.
func (o *op) planFile(it deploy.Item) File {
	f := File{Path: it.Rel, Size: it.Size, Include: it.Include, Risky: it.Risky, Overlay: it.Overlay, Gone: it.Gone}
	st := o.state(it)
	f.Pulled = it.Pulled || st.Pulled
	f.Kept = f.Pulled && o.kept[it.Rel]
	f.Drift, f.Conflict = st.Drift, st.Conflict
	if it.Op == deploy.Delete {
		f.Change, f.CaseOf = Removed, it.CaseOf
		f.Size = st.Size
		if st.Size <= maxCountSize {
			if server, ok := o.serverCopy(it); ok {
				_, f.Del, f.Lines = gitdiff.Count(server, nil)
			}
		}
		return f
	}
	switch {
	case it.Kind == gitdiff.Renamed && it.OldRel != "":
		f.Change, f.OldPath = Renamed, it.OldRel
	case !st.Exists:
		f.Change = Added
	default:
		f.Change = Modified
	}
	if it.Include || it.Size > maxCountSize || st.Size > maxCountSize {
		return f
	}
	local, err := os.ReadFile(it.Local)
	if err != nil {
		return f
	}
	server, ok := o.serverCopy(it)
	f.Add, f.Del, f.Lines = gitdiff.Count(server, local)
	f.LineEndings = ok && eol.Only(server, local)
	return f
}

// itemDiff is the unified diff of what an item changes on the server.
func (o *op) itemDiff(it deploy.Item) string {
	if it.Include || it.Size > maxCountSize {
		return ""
	}
	server, _ := o.serverCopy(it)
	var local []byte
	if it.Op == deploy.Upload {
		b, err := os.ReadFile(it.Local)
		if err != nil {
			return err.Error()
		}
		local = b
	}
	if _, _, text := gitdiff.Count(server, local); !text {
		return ""
	}
	d, err := gitdiff.UnifiedDiff(it.Rel+" (server)", server, it.Rel+" (new)", local)
	if err != nil {
		return err.Error()
	}
	return d
}

// diff shows how the server copy differs from what hoist expected there.
func (o *op) diff(st deploy.State) string {
	if !st.Exists {
		return ""
	}
	server, err := os.ReadFile(filepath.Join(o.backupDir(), filepath.FromSlash(st.Saved)))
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

// execute runs an approved selection.
func (o *op) execute(ctx context.Context, a deploy.Approval, on func(deploy.Event)) deploy.Outcome {
	out := deploy.Execute(ctx, a, on)
	o.marked = out.MarkerChanged
	return out
}

// fromGit counts items that are neither include-pattern files nor added from
// the overlay; only those decide whether a push deployed its whole range.
func fromGit(items []deploy.Item) int {
	n := 0
	for _, it := range items {
		if !it.Include && !it.Overlay && !it.Pulled {
			n++
		}
	}
	return n
}

// exitCode maps an outcome to the documented exit codes.
func exitCode(out deploy.Outcome, cancelled bool) int {
	switch out.State {
	case deploy.Complete:
		return ExitOK
	case deploy.Inconsistent, deploy.TaskFailed:
		return ExitInconsistent
	case deploy.Unchanged:
		if cancelled && failedCount(out) == 0 {
			switch out.Stage {
			case deploy.StageUpload, deploy.StageBuild, deploy.StageRelease, deploy.StageShared, deploy.StageBeforeSwitch, deploy.StageRecheck:
				return ExitAbort
			}
		}
		var ch *deploy.ChangedError
		if errors.As(out.Err, &ch) {
			return ExitDrift
		}
		var ce *deploy.ConflictError
		if errors.As(out.Err, &ce) {
			return ExitUsage
		}
	}
	return ExitFailure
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

// CreateFolder creates dir on the server through the gate; the person
// confirmed it in the picker. It returns the backup id, so hoist rollback removes it again.
func (a *App) CreateFolder(ctx context.Context, s *Session, c remote.Client, dir string) (string, error) {
	// Before the remote root exists (hoist init picks it, or this creates
	// it) there is no .hoist/ to lock.
	if root := s.Target.RemoteRoot; root != "" && rootExists(ctx, c, root) {
		release, err := a.lockRun(ctx, s, c, "mkdir")
		if err != nil {
			var le *meta.LockedError
			if errors.As(err, &le) {
				return "", fmt.Errorf("%v; nothing was created", le)
			}
			return "", err
		}
		defer release()
	}
	o := a.newOp(s, c, deploy.KindMkdir)
	o.spec.Mkdirs = []string{dir}
	if _, raw, err := (meta.Store{C: c, Root: s.Target.RemoteRoot}).ReadMarker(ctx); err == nil || raw != nil {
		o.spec.PrevMarker = raw
	}
	prep, err := deploy.PrepareDirs(ctx, c, o.spec)
	if err != nil {
		return "", err
	}
	o.prep = prep
	defer o.discard()
	appr, err := deploy.Authorize(prep, deploy.Request{Confirm: deploy.ConfirmInteractive})
	if err != nil {
		return "", err
	}
	out := o.execute(ctx, appr, nil)
	if out.State != deploy.Complete {
		return "", fmt.Errorf("create %s: %v", dir, out.Err)
	}
	return o.backupID(), nil
}

func rootExists(ctx context.Context, c remote.Client, root string) bool {
	e, err := c.Stat(ctx, root)
	return err == nil && e.IsDir
}
