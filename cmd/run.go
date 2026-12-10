package cmd

import (
	"context"
	"fmt"
	"os"
	"path/filepath"

	"github.com/rasalas/hoist/internal/config"
	"github.com/rasalas/hoist/internal/deploy"
	"github.com/rasalas/hoist/internal/gitdiff"
	"github.com/rasalas/hoist/internal/meta"
	"github.com/rasalas/hoist/internal/remote"
)

// op is one run against a connected server: the spec handed to the gate
// and, once inspected, the prepared run (ADR 024).
type op struct {
	sess      *session
	client    remote.Client
	spec      deploy.Spec
	prep      *deploy.Prepared
	baseLabel string // e.g. "base a1b2c3d" for diff headers
	baseNote  string // why drift is not checked, if it is not
	marked    bool   // the run wrote or removed the deploy marker
}

func newOp(s *session, c remote.Client, kind string) *op {
	t := s.target
	return &op{sess: s, client: c, spec: deploy.Spec{Strategy: s.strategy, Kind: kind, Target: t.Name, Live: t.IsLive(), RemoteRoot: t.RemoteRoot, Temp: t.TempFile(),
		Backups: deploy.Backups{Dir: filepath.Join(s.project.Root, config.BackupsDir)}}}
}

// inspect backs up the remote files the candidates touch into a new backup
// folder and drops uploads the server already has.
func (o *op) inspect(ctx context.Context, progress func(done, total int)) error {
	prep, err := deploy.Prepare(ctx, o.client, o.spec, progress)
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

// discard drops the backup unless a run changed the server.
func (o *op) discard() {
	if o.prep != nil {
		o.prep.Discard()
	}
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

// createFolder creates dir on the server through the gate; the person
// confirmed it in the picker.
func createFolder(ctx context.Context, s *session, c remote.Client, dir string) (string, error) {
	o := newOp(s, c, deploy.KindMkdir)
	o.spec.Mkdirs = []string{dir}
	if _, raw, err := (meta.Store{C: c, Root: s.target.RemoteRoot}).ReadMarker(ctx); err == nil || raw != nil {
		o.spec.PrevMarker = raw
	}
	prep, err := deploy.PrepareDirs(ctx, c, o.spec)
	if err != nil {
		return "", err
	}
	o.prep = prep
	defer o.discard()
	a, err := deploy.Authorize(prep, deploy.Request{Confirm: deploy.ConfirmInteractive})
	if err != nil {
		return "", err
	}
	out := o.execute(ctx, a, nil)
	if out.State != deploy.Complete {
		return "", fmt.Errorf("create %s: %v", dir, out.Err)
	}
	return o.backupID(), nil
}
