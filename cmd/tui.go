package cmd

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"

	"github.com/rasalas/hoist/internal/config"
	"github.com/rasalas/hoist/internal/deploy"
	"github.com/rasalas/hoist/internal/gitdiff"
	"github.com/rasalas/hoist/internal/remote"
	"github.com/rasalas/hoist/internal/term"
	"github.com/rasalas/hoist/internal/ui/format"
	"github.com/rasalas/hoist/internal/ui/tui"
)

func targetInfo(s *session) tui.TargetInfo {
	t := s.target
	return tui.TargetInfo{
		Live: t.IsLive(), EnvLabel: envLabel(t), URL: t.URL(), Host: t.Host, RemoteRoot: t.RemoteRoot,
		Name: t.Name, Source: s.project.Source, Auth: authLabel(t),
	}
}

// tuiConnect dials with prompts, host key questions and warnings routed to modals.
func tuiConnect(t *config.Target, trustNew bool) tui.ConnectFunc {
	return func(ctx context.Context, b *tui.Bridge) (remote.Client, string, error) {
		c := newConnector(t, trustNew)
		c.prompter, c.confirmHK, c.warn = b, b.ConfirmHostKey, b.Warn
		client, err := c.dial(ctx)
		if err != nil {
			return nil, "", err
		}
		return client, c.AuthSource(), nil
	}
}

func runPushTUI(pl *planned) error {
	info := targetInfo(pl.sess)
	rangeLabel := "explicit paths"
	if r := pl.rng; r != nil {
		rangeLabel = fmt.Sprintf("%s..HEAD (%d %s)", r.BaseRef, r.Commits, plural(r.Commits, "commit"))
		info.Extra = fmt.Sprintf("base: %s (%s)", r.BaseRef, gitdiff.Short(r.Base))
	}
	in := tui.PushInput{
		Theme: term.T, Target: info, RangeLabel: rangeLabel,
		Uploads: pl.plan.Uploads, Deletes: pl.plan.Deletes, DeletesArmed: pushFlags.delete,
		Temp: pl.sess.target.TempFile(), Connect: tuiConnect(pl.sess.target, pushFlags.trustHost),
	}
	if n := len(pl.dirty); n > 0 {
		in.DirtyNotice = fmt.Sprintf("Working tree has %d uncommitted %s not in this diff (re-run with --uncommitted to include)", n, plural(n, "file"))
	}
	if pl.dirtyPlanned > 0 {
		in.DirtyNotice = fmt.Sprintf("%d planned %s uncommitted edits; the working-tree version is uploaded", pl.dirtyPlanned, plural(pl.dirtyPlanned, "file has", "files have"))
	}
	out, err := tui.RunPush(in)
	if out.Client != nil {
		defer out.Client.Close()
	}
	if err != nil {
		return failure(err)
	}
	if out.ConnectErr != nil {
		if out.Aborted || errors.Is(out.ConnectErr, tui.ErrCancelled) {
			fmt.Fprintln(term.E, "Aborted; nothing uploaded.")
			return silentExit(exitAbort)
		}
		return failure(out.ConnectErr)
	}
	if len(out.Results) == 0 {
		fmt.Fprintln(term.E, "Aborted; nothing uploaded.")
		return silentExit(exitAbort)
	}
	// Leave a record in the scrollback after the alt screen closes.
	sum := deploy.Summarize(out.Results)
	for _, r := range out.Results {
		switch r.Status {
		case deploy.Done:
			term.Pass(fmt.Sprintf("%-6s %s", r.Item.Op, r.Item.Rel))
		case deploy.Failed:
			term.Fail(fmt.Sprintf("%-6s %s — %v", r.Item.Op, r.Item.Rel, r.Err))
		default:
			term.Warn(fmt.Sprintf("%-6s %s not attempted", r.Item.Op, r.Item.Rel))
		}
	}
	fmt.Fprintf(term.W, "%d uploaded (%s), %d deleted, %d failed, %d not attempted in %s → %s\n",
		sum.Uploaded, format.Size(sum.Bytes), sum.Deleted, sum.Failed, sum.Skipped, format.Duration(out.Took), pl.sess.target.Host)
	switch {
	case sum.OK():
		return nil
	case out.Aborted && sum.Failed == 0:
		return silentExit(exitAbort)
	default:
		return silentExit(exitFailure)
	}
}

func runBrowseTUI(s *session, dir string) error {
	t := s.target
	local := t.LocalDir(s.project.Root)
	out, err := tui.RunBrowse(tui.BrowseInput{
		Theme: term.T, Target: targetInfo(s), Start: dir,
		Connect: tuiConnect(t, remoteFlags.trustHost),
		LocalPath: func(remotePath string) string {
			// Suggest the matching local file when the path lies below the remote root.
			rel, ok := remote.Rel(t.RemoteRoot, remotePath)
			if !ok {
				return ""
			}
			return filepath.Join(local, filepath.FromSlash(rel))
		},
	})
	if out.Client != nil {
		defer out.Client.Close()
	}
	if err != nil {
		return failure(err)
	}
	if out.ConnectErr != nil {
		if errors.Is(out.ConnectErr, tui.ErrCancelled) {
			return silentExit(exitAbort)
		}
		return failure(out.ConnectErr)
	}
	return nil
}
