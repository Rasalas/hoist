package deploy

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"time"

	"github.com/rasalas/hoist/internal/agent"
	"github.com/rasalas/hoist/internal/meta"
	"github.com/rasalas/hoist/internal/remote"
)

// Setup prepares the server for a run's tasks and undoes that afterwards:
// the PHP agent (ADR 052). Start runs after the confirmation, before the
// first task; on a file-phase run before the swap, so a failure leaves the
// server unchanged. Stop runs on every path once Start was called.
type Setup struct {
	Start func(ctx context.Context) error
	Stop  func(ctx context.Context) error
}

// removeTimeout bounds removing the agent, also after ctrl+c.
const removeTimeout = 30 * time.Second

// UploadAgent puts the PHP agent on the server: its key into .hoist/ below
// metaRoot when the script keeps none, then the script into webRoot. It
// runs only inside an approved run. remove takes everything away again;
// call it on every path, also when UploadAgent fails.
func UploadAgent(ctx context.Context, c remote.Client, webRoot, metaRoot string, s *agent.Script) (remove func(ctx context.Context) error, err error) {
	paths := append([]string{meta.AgentScript(webRoot, s.ID)}, meta.AgentFiles(metaRoot, s.ID)...)
	remove = func(ctx context.Context) error {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), removeTimeout)
		defer cancel()
		var errs []error
		for _, p := range paths {
			rerr := c.Remove(ctx, p)
			if rerr == nil || errors.Is(rerr, fs.ErrNotExist) {
				continue
			}
			// FTP answers a missing file with a bare 550.
			if _, serr := c.Stat(ctx, p); errors.Is(serr, fs.ErrNotExist) {
				continue
			}
			errs = append(errs, fmt.Errorf("could not remove %s (%v); hoist clean removes it", p, rerr))
		}
		return errors.Join(errs...)
	}
	if e, err := c.Stat(ctx, webRoot); err != nil || !e.IsDir {
		return remove, fmt.Errorf("the web root %s is not a folder on the server (check public_dir): %v", webRoot, err)
	}
	if s.KeyInFile {
		if err := c.Upload(ctx, bytes.NewReader(s.KeyFile()), meta.AgentFile(metaRoot, s.ID, meta.AgentKey)); err != nil {
			return remove, fmt.Errorf("upload the PHP agent's key: %w", err)
		}
	}
	if err := c.Upload(ctx, bytes.NewReader(s.Source()), paths[0]); err != nil {
		return remove, fmt.Errorf("upload the PHP agent: %w", err)
	}
	return remove, nil
}
