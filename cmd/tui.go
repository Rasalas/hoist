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

// tuiConnect dials with prompts, host key questions and warnings routed to
// modals. With reconnect, reads redial once after the server dropped an idle
// session, reusing the secrets of the first login.
func tuiConnect(t *config.Target, trustNew, reconnect bool) tui.ConnectFunc {
	return func(ctx context.Context, b *tui.Bridge) (remote.Client, string, error) {
		c := newConnector(t, trustNew)
		c.prompter, c.confirmHK, c.warn, c.info = b, b.ConfirmHostKey, b.Warn, b.Info
		client, err := c.dial(ctx)
		if err != nil {
			return nil, "", err
		}
		if reconnect {
			client = remote.Reconnecting(client, c.dial)
		}
		return client, c.AuthSource(), nil
	}
}

// markerExtra is the banner line for the deploy marker.
func markerExtra(pl *planned) string {
	switch {
	case pl.marker != nil:
		return fmt.Sprintf("deployed: %s (%s)", gitdiff.Short(pl.marker.Commit), markerSummary(pl.marker))
	case pl.markerRead:
		return "deployed: no marker yet"
	}
	return ""
}

func appBarRange(pl *planned) string {
	if r := pl.rng; r != nil {
		return fmt.Sprintf("%s..HEAD (%d %s)", gitdiff.Short(r.Base), r.Commits, plural(r.Commits, "commit"))
	}
	return rangeLabel(pl)
}

// reviewOf turns a prepared op into what the review screen shows.
func reviewOf(o *op, uploads, deletes []deploy.Item) *tui.Review {
	r := &tui.Review{Uploads: uploads, Deletes: deletes, Drift: map[string]tui.Drift{}}
	if o.insp != nil {
		r.Leftovers = o.insp.Leftovers
		for _, st := range o.insp.Drifted(append(append([]deploy.Item{}, uploads...), deletes...)) {
			r.Drift[st.Item.Remote] = tui.Drift{Reason: st.Drift, Diff: o.diff(st)}
		}
	}
	if n := len(o.identical); n > 0 {
		r.Notices = append(r.Notices, fmt.Sprintf("%d %s already identical on the server and not listed", n, plural(n, "file is", "files are")))
	}
	if o.baseNote != "" {
		r.Notices = append(r.Notices, o.baseNote)
	}
	return r
}

func runPushTUI(pl *planned) error {
	info := targetInfo(pl.sess)
	var o *op
	in := tui.PushInput{
		Theme: term.T, Target: info, Title: "push", Verb: "Upload", DeletesArmed: pushFlags.delete, Force: pushFlags.force,
		Temp: pl.sess.target.TempFile(), Connect: tuiConnect(pl.sess.target, pushFlags.trustHost, false),
		Prepare: func(ctx context.Context, c remote.Client, progress func(string)) (*tui.Review, error) {
			var err error
			o, err = pushOp(ctx, pl, c, true, func(done, total int) {
				progress(fmt.Sprintf("Backing up and checking server files: %d of %d", done, total))
			})
			if err != nil {
				return nil, err
			}
			r := reviewOf(o, o.uploads, o.deletes)
			r.RangeLabel, r.Extra = appBarRange(pl), markerExtra(pl)
			if n := len(pl.dirty); n > 0 {
				r.Notices = append(r.Notices, fmt.Sprintf("Working tree has %d uncommitted %s not in this diff (re-run with --uncommitted to include)", n, plural(n, "file")))
			}
			if pl.dirtyPlanned > 0 {
				r.Notices = append(r.Notices, fmt.Sprintf("%d planned %s uncommitted edits; the working-tree version is uploaded", pl.dirtyPlanned, plural(pl.dirtyPlanned, "file has", "files have")))
			}
			if pl.includeChanges > 0 && !withIncludes(pl) {
				r.Notices = append(r.Notices, includeHint(pl))
			}
			if pl.empty() {
				r.Empty = "Nothing to hoist: no changes in " + rangeLabel(pl) + "."
			} else if len(o.uploads)+len(o.deletes) == 0 {
				r.Empty = "Nothing to hoist: the server already has every planned file."
			}
			return r, nil
		},
		Execute: func(ctx context.Context, c remote.Client, ups, dels []deploy.Item, clean bool, on func(deploy.Event)) deploy.Outcome {
			out, _ := o.execute(ctx, ups, dels, clean, on)
			return out
		},
	}
	res, err := tui.RunPush(in)
	if res.Client != nil {
		defer res.Client.Close()
	}
	return finishTUI(res, err, o, "push")
}

// finishTUI prints a scrollback record after the alt screen closes and maps the exit code.
func finishTUI(res tui.PushOutcome, err error, o *op, verb string) error {
	if err != nil {
		return failure(err)
	}
	if o != nil {
		o.finish(res.Outcome)
	}
	switch {
	case res.ConnectErr != nil:
		if res.Aborted || errors.Is(res.ConnectErr, tui.ErrCancelled) {
			fmt.Fprintln(term.E, "Aborted; nothing changed.")
			return silentExit(exitAbort)
		}
		return failure(res.ConnectErr)
	case res.PrepareErr != nil:
		var ee *exitError
		if errors.As(res.PrepareErr, &ee) {
			return res.PrepareErr
		}
		return failure(res.PrepareErr)
	case res.Outcome == nil:
		if o != nil && len(o.uploads)+len(o.deletes) == 0 {
			fmt.Fprintln(term.W, "Nothing to "+verb+".")
			return nil
		}
		fmt.Fprintln(term.E, "Aborted; nothing changed.")
		return silentExit(exitAbort)
	}
	out := *res.Outcome
	for _, r := range out.Results {
		switch r.Status {
		case deploy.Done:
			term.Pass(fmt.Sprintf("%-6s %s", r.Item.Op, r.Item.Rel))
		case deploy.Failed:
			term.Fail(fmt.Sprintf("%-6s %s — %v", r.Item.Op, r.Item.Rel, r.Err))
		case deploy.RolledBack:
			term.Warn(fmt.Sprintf("%-6s %s restored from the backup", r.Item.Op, r.Item.Rel))
		default:
			term.Warn(fmt.Sprintf("%-6s %s not applied", r.Item.Op, r.Item.Rel))
		}
	}
	for _, e := range out.RestoreErrs {
		term.Fail("restore " + e.Error())
	}
	sum := deploy.Summarize(out.Results)
	fmt.Fprintf(term.W, "%s: %d uploaded (%s), %d deleted, %d failed in %s → %s\n",
		out.State, sum.Uploaded, format.Size(sum.Bytes), sum.Deleted, sum.Failed, format.Duration(out.Took), o.sess.target.Host)
	if out.Live() {
		if o.marked {
			fmt.Fprint(term.W, "Deploy marker updated. ")
		}
		fmt.Fprintf(term.W, "Backup: %s (hoist rollback %s)\n", o.backupID, o.backupID)
	}
	if code := exitCode(out, res.Aborted); code != exitOK {
		return silentExit(code)
	}
	return nil
}

func runBrowseTUI(s *session, dir string) error {
	t := s.target
	local := t.LocalDir(s.project.Root)
	out, err := tui.RunBrowse(tui.BrowseInput{
		Theme: term.T, Target: targetInfo(s), Start: dir,
		Connect: tuiConnect(t, remoteFlags.trustHost, true),
		LocalPath: func(remotePath string) string {
			// Suggest the matching local file when the path lies below the remote root.
			rel, ok := remote.Rel(t.RemoteRoot, remotePath)
			if !ok {
				return ""
			}
			return filepath.Join(local, filepath.FromSlash(rel))
		},
		Edit: browseEdit(s),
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
