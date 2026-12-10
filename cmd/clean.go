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
	"github.com/rasalas/hoist/internal/ui/prompt"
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
	c, err := newConnector(t, cleanFlags.trustHost).dial(ctx)
	if err != nil {
		return failure(err)
	}
	defer c.Close()
	found, err := deploy.FindLeftovers(c, t.RemoteRoot, dir, skip)
	if errors.Is(err, fs.ErrNotExist) {
		return usagef("%s does not exist on the server", dir)
	}
	if err != nil {
		return failure(err)
	}
	if len(found) == 0 {
		fmt.Fprintf(term.W, "No leftover temp files below %s.\n", dir)
		return nil
	}
	fmt.Fprintf(term.W, "%d leftover %s below %s:\n", len(found), plural(len(found), "file"), dir)
	for _, p := range found {
		fmt.Fprintf(term.W, "  %s\n", p)
	}
	if cleanFlags.dryRun {
		fmt.Fprintln(term.W, "Dry run: nothing was removed.")
		return nil
	}
	if !cleanFlags.yes {
		if !ui.stdinTTY {
			return usagef("refusing to remove files without confirmation; re-run with --yes")
		}
		ok, err := prompt.YesNo("Remove them?", false)
		if err != nil {
			return err
		}
		if !ok {
			return silentExit(exitAbort)
		}
	}
	failed := 0
	for _, p := range found {
		if err := c.Remove(p); err != nil && !errors.Is(err, fs.ErrNotExist) {
			term.Warn(fmt.Sprintf("could not remove %s: %v", p, err))
			failed++
		}
	}
	if failed > 0 {
		return failure(fmt.Errorf("%d of %d files could not be removed", failed, len(found)))
	}
	term.Pass(fmt.Sprintf("Removed %d %s.", len(found), plural(len(found), "file")))
	return nil
}
