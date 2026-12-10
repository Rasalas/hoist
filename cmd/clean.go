package cmd

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/signal"
	"path/filepath"
	"strings"

	"github.com/rasalas/hoist/internal/deploy"
	"github.com/rasalas/hoist/internal/remote"
	"github.com/rasalas/hoist/internal/term"
	"github.com/rasalas/hoist/internal/ui/tui"
	"github.com/rasalas/hoist/internal/ui/view"
	"github.com/spf13/cobra"
)

type cleanOptions struct {
	yes       bool
	dryRun    bool
	trustHost bool
	plan      bool
	apply     string
}

func newCleanCmd(c *cli) *cobra.Command {
	o := &cleanOptions{}
	cmd := &cobra.Command{
		Use:   "clean [remote-dir]",
		Short: "Remove temp files that interrupted runs left on the server",
		Long: `Find and remove files named .NAME.hoist-ID.tmp and .NAME.hoist-ID.tmp.bak
below the remote root, or below remote-dir (relative to the remote root).
They are left behind when a connection drops mid-upload. Directories that are
never deployed (ignored, e.g. uploads or cache) are not searched unless named.

Removing is confirmed like a push: on a terminal in the action row; without
one, staging and dev targets accept --yes and LIVE targets need --plan and
--apply.`,
		Example: `  hoist clean --dry-run
  hoist clean -t staging --yes
  hoist clean --plan && hoist clean --apply 3f9c2a1b
  hoist clean wp-content/themes`,
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error { return c.runClean(cmd, args, o) },
	}
	f := cmd.Flags()
	f.BoolVarP(&o.yes, "yes", "y", false, "skip the confirmation for staging/dev targets")
	f.BoolVarP(&o.dryRun, "dry-run", "n", false, "only list the files")
	f.BoolVar(&o.trustHost, "trust-host-key", false, "accept and save an unknown SFTP host key")
	addPlanApplyFlags(cmd, &o.plan, &o.apply)
	return cmd
}

func (c *cli) runClean(cmd *cobra.Command, args []string, o *cleanOptions) error {
	p, err := c.loadProject()
	if err != nil {
		return err
	}
	var saved *savedPlan
	if o.apply != "" {
		if err := applyConflicts(cmd, args); err != nil {
			return err
		}
		if saved, err = c.loadPlan(p.Root, o.apply, "clean"); err != nil {
			return err
		}
		args = saved.Options.Paths
		if c.flags.target == "" {
			c.flags.target = saved.Target.Name
		}
	}
	s, err := c.loadSession()
	if err != nil {
		return err
	}
	t := s.target
	if saved != nil {
		if err := saved.checkTarget(t); err != nil {
			return err
		}
	}
	m, err := deploy.NewMapper(s.project.Root, t)
	if err != nil {
		return usageErr(err)
	}
	dir := t.RemoteRoot
	named := ""
	if len(args) == 1 {
		named = strings.Trim(filepath.ToSlash(args[0]), "/")
		if named == ".." || strings.HasPrefix(named, "../") || strings.Contains(named, "/../") {
			return usagef("%s is outside the remote root", args[0])
		}
		dir = remote.Join(t.RemoteRoot, named)
	}
	skip := func(rel string, isDir bool) bool {
		if named != "" && (rel == named || strings.HasPrefix(rel, named+"/")) {
			return false
		}
		return isDir && m.SkipsDir(filepath.Join(m.LocalDir, filepath.FromSlash(rel)))
	}
	yes := o.yes && !t.IsLive()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	scr := c.newScreen("clean", projectMeta(s))
	defer scr.stop()
	client, conn, err := scr.connect(ctx, t, o.trustHost)
	if err != nil {
		return failure(err)
	}
	defer client.Close()
	scr.spin("Looking for leftover temp files")
	run := newOp(s, client, "")
	run.prep, err = deploy.PrepareLeftovers(ctx, client, run.spec, dir, skip)
	scr.stop()
	scr.print(scr.targetCard(s, connStatus(client, conn)))
	if errors.Is(err, fs.ErrNotExist) {
		return usagef("%s does not exist on the server", dir)
	}
	if err != nil {
		return failure(err)
	}
	found := run.prep.LeftoverEntries()
	plan := view.Plan{Title: "Leftovers", Meta: []string{"below " + dir}, Flat: true,
		Empty: "No leftover temp files below " + dir + "."}
	for _, e := range found {
		plan.Deletes = append(plan.Deletes, view.File{Path: strings.TrimPrefix(strings.TrimPrefix(e.Path, t.RemoteRoot), "/"), Sym: view.Removed, Size: e.Size})
	}
	if len(found) > 0 {
		plan.Meta = append(plan.Meta, fmt.Sprintf("%d %s", len(found), plural(len(found), "file")))
	}
	req := deploy.Request{Armed: true, Clean: true}
	if saved != nil {
		req.Confirm, req.Plan = deploy.ConfirmPlan, saved.gate()
		a, err := deploy.Authorize(run.prep, req)
		var drift *deploy.PlanDriftError
		if errors.As(err, &drift) {
			return saved.drifted(&flow{scr: scr, rep: c.newRunReport("clean", nil)}, drift.Reason)
		}
		if err != nil {
			return failure(err)
		}
		scr.print(view.PlanCard(term.T, plan, term.Width))
		err = cleanRun(ctx, scr, a, len(found))
		if run.prep.Executed() {
			_ = os.Remove(saved.path)
		}
		return err
	}
	scr.print(view.PlanCard(term.T, plan, term.Width))
	if len(found) == 0 {
		return nil
	}
	if o.dryRun {
		fmt.Fprintln(term.W, "Dry run: nothing was removed.")
		return nil
	}
	if o.plan {
		return saveCleanPlan(scr, run, named)
	}
	switch {
	case yes:
		req.Confirm = deploy.ConfirmYes
	case c.ui.interactive:
		res, err := tui.RunReview(tui.ReviewInput{Theme: term.T, Verb: "Remove", Target: t.Name, Env: envLabel(t), Plan: plan, Armed: true,
			Ask: func(_, d int, _ int64) string {
				return fmt.Sprintf("Remove %d leftover %s on %s?", d, plural(d, "file"), t.Name)
			},
			Diff: func(bool, int) string { return "" }}, term.Width, term.Height())
		fmt.Fprintln(term.W)
		if err != nil {
			return err
		}
		req.Leftovers = []string{}
		for i, on := range res.Deletes {
			if on {
				req.Leftovers = append(req.Leftovers, found[i].Path)
			}
		}
		req.Confirm = deploy.ConfirmInteractive
	case c.ui.stdinTTY:
		ok, err := c.rt.YesNo("Remove them?", false)
		if err != nil {
			return err
		}
		if !ok {
			return silentExit(exitAbort)
		}
		req.Confirm = deploy.ConfirmInteractive
	}
	a, err := deploy.Authorize(run.prep, req)
	if errors.Is(err, deploy.ErrUnconfirmed) || errors.Is(err, deploy.ErrYesOnLive) {
		return refuseUnconfirmed("clean", t.IsLive(), yes)
	}
	if err != nil {
		return failure(err)
	}
	return cleanRun(ctx, scr, a, len(a.Leftovers()))
}

// cleanRun removes the approved leftovers and prints the result.
func cleanRun(ctx context.Context, scr *screen, a deploy.Approval, n int) error {
	out := deploy.Execute(ctx, a, nil)
	if out.Err != nil {
		return failure(out.Err)
	}
	var bad []view.Part
	for _, w := range out.Warnings {
		bad = append(bad, view.Bad(term.T, w))
	}
	if len(bad) > 0 {
		title := fmt.Sprintf("%d of %d files could not be removed", len(bad), n)
		scr.message(false, title, bad...)
		return silentExit(exitFailure)
	}
	scr.message(true, fmt.Sprintf("Removed %d leftover %s", len(out.Cleaned), plural(len(out.Cleaned), "file")))
	return nil
}

// saveCleanPlan stores the leftovers found as a plan for --apply.
func saveCleanPlan(scr *screen, o *op, named string) error {
	f := &flow{scr: scr, o: o, rep: scr.c.newRunReport("clean", nil), armed: true}
	sp, err := newSavedPlan("clean", f)
	if err != nil {
		return failure(err)
	}
	if named != "" {
		sp.Options.Paths = []string{named}
	}
	return storePlan(f, "clean", sp)
}
