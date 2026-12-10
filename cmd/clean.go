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
	"github.com/rasalas/hoist/internal/meta"
	"github.com/rasalas/hoist/internal/remote"
	"github.com/rasalas/hoist/internal/term"
	"github.com/rasalas/hoist/internal/ui/tui"
	"github.com/rasalas/hoist/internal/ui/view"
	"github.com/spf13/cobra"
)

var cleanFlags struct {
	yes       bool
	dryRun    bool
	trustHost bool
}

var cleanCmd = &cobra.Command{
	Use:   "clean [remote-dir]",
	Short: "Remove temp files that interrupted runs left on the server",
	Long: `Find and remove files named .NAME.hoist-ID.tmp and .NAME.hoist-ID.tmp.bak
below the remote root, or below remote-dir (relative to the remote root).
They are left behind when a connection drops mid-upload. Directories that are
never deployed (ignored, e.g. uploads or cache) are not searched unless named.`,
	Example: `  hoist clean --dry-run
  hoist clean -t staging --yes
  hoist clean wp-content/themes`,
	Args: cobra.MaximumNArgs(1),
	RunE: runClean,
}

func init() {
	f := cleanCmd.Flags()
	f.BoolVarP(&cleanFlags.yes, "yes", "y", false, "remove without asking")
	f.BoolVarP(&cleanFlags.dryRun, "dry-run", "n", false, "only list the files")
	f.BoolVar(&cleanFlags.trustHost, "trust-host-key", false, "accept and save an unknown SFTP host key")
	rootCmd.AddCommand(cleanCmd)
}

func runClean(cmd *cobra.Command, args []string) error {
	s, err := loadSession()
	if err != nil {
		return err
	}
	t := s.target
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

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	scr := newScreen("clean", projectMeta(s))
	defer scr.stop()
	c, conn, err := scr.connect(ctx, t, cleanFlags.trustHost)
	if err != nil {
		return failure(err)
	}
	defer c.Close()
	scr.spin("Looking for leftover temp files")
	found, err := meta.FindLeftovers(ctx, c, t.RemoteRoot, dir, skip)
	scr.stop()
	scr.print(scr.targetCard(s, connStatus(c, conn)))
	if errors.Is(err, fs.ErrNotExist) {
		return usagef("%s does not exist on the server", dir)
	}
	if err != nil {
		return failure(err)
	}
	plan := view.Plan{Title: "Leftovers", Meta: []string{"below " + dir}, Flat: true,
		Empty: "No leftover temp files below " + dir + "."}
	for _, e := range found {
		plan.Deletes = append(plan.Deletes, view.File{Path: strings.TrimPrefix(strings.TrimPrefix(e.Path, t.RemoteRoot), "/"), Sym: view.Removed, Size: e.Size})
	}
	if len(found) > 0 {
		plan.Meta = append(plan.Meta, fmt.Sprintf("%d %s", len(found), plural(len(found), "file")))
	}
	scr.print(view.PlanCard(term.T, plan, term.Width))
	if len(found) == 0 {
		return nil
	}
	if cleanFlags.dryRun {
		fmt.Fprintln(term.W, "Dry run: nothing was removed.")
		return nil
	}
	switch {
	case cleanFlags.yes:
	case ui.interactive:
		res, err := tui.RunReview(tui.ReviewInput{Theme: term.T, Verb: "Remove", Target: t.Name, Env: envLabel(t), Plan: plan, Armed: true,
			Ask: func(_, d int, _ int64) string {
				return fmt.Sprintf("Remove %d leftover %s on %s?", d, plural(d, "file"), t.Name)
			},
			Diff: func(bool, int) string { return "" }}, term.Width, term.Height())
		fmt.Fprintln(term.W)
		if err != nil {
			return err
		}
		var keep []remote.Entry
		for i, on := range res.Deletes {
			if on {
				keep = append(keep, found[i])
			}
		}
		found = keep
	case ui.stdinTTY:
		ok, err := promptYesNo("Remove them?", false)
		if err != nil {
			return err
		}
		if !ok {
			return silentExit(exitAbort)
		}
	default:
		return usagef("refusing to remove files without confirmation; re-run with --yes")
	}
	var bad []view.Part
	for _, e := range found {
		if err := c.Remove(ctx, e.Path); err != nil && !errors.Is(err, fs.ErrNotExist) {
			bad = append(bad, view.Bad(term.T, fmt.Sprintf("%s: %v", e.Path, err)))
		}
	}
	if len(bad) > 0 {
		title := fmt.Sprintf("%d of %d files could not be removed", len(bad), len(found))
		scr.message(false, title, bad...)
		return silentExit(exitFailure)
	}
	scr.message(true, fmt.Sprintf("Removed %d leftover %s", len(found), plural(len(found), "file")))
	return nil
}
