package cmd

import (
	"os"
	"path/filepath"
	"runtime"
	"time"

	"github.com/rasalas/hoist/internal/app"
	"github.com/rasalas/hoist/internal/ui/presenter"
	"github.com/rasalas/hoist/internal/update"
	"github.com/spf13/cobra"
)

func newUpdateCmd(c *cli) *cobra.Command {
	o := &app.UpdateOptions{}
	cmd := &cobra.Command{
		Use:   "update",
		Short: "Replace hoist with the latest release",
		Long: `Download the latest release of hoist (or --version) for this system from
GitHub, check it against the release's checksums.txt and replace the running
binary with it.

A hoist installed with Homebrew or go install is updated by that tool; hoist
update prints the command. After other commands hoist mentions a newer
release at most once a day; HOIST_NO_UPDATE_CHECK=1 turns that off.`,
		Example: `  hoist update
  hoist update --check
  hoist update --version 0.3.1`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx, stop := c.signals()
			defer stop()
			return c.human().Update(ctx, *o)
		},
	}
	f := cmd.Flags()
	f.BoolVar(&o.Check, "check", false, "only say whether a newer release exists")
	f.StringVar(&o.Version, "version", "", "install this release instead of the latest (e.g. 0.3.1)")
	return cmd
}

// noNotice reports commands after which the update notice never shows.
func noNotice(name string) bool {
	switch name {
	case "update", "version", "demo", "help", "completion", cobra.ShellCompRequestCmd, cobra.ShellCompNoDescRequestCmd:
		return true
	}
	return false
}

// startUpdateCheck starts the daily check for a newer release when this run
// may show the notice: a release build on a terminal, outside CI and demos,
// without machine-readable output.
func (c *cli) startUpdateCheck(cmd *cobra.Command) {
	rt := c.rt
	if !rt.Release || !rt.StdinTTY || !rt.StdoutTTY || c.demo != nil || noNotice(cmd.Name()) {
		return
	}
	for _, k := range []string{"HOIST_NO_UPDATE_CHECK", "CI", "HOIST_DEMO"} {
		if rt.Getenv(k) != "" {
			return
		}
	}
	for _, f := range []string{"json", "porcelain"} {
		if fl := cmd.Flags().Lookup(f); fl != nil && fl.Changed {
			return
		}
	}
	c.update = app.StartUpdateCheck(rt)
}

// updateNotice prints the notice after a run that was not aborted.
func (c *cli) updateNotice(err error, wait time.Duration) {
	if c.update == nil || exitCodeOf(err) == exitAbort {
		return
	}
	if msg := c.update.Notice(wait); msg != "" {
		presenter.UpdateNotice(c.rt, presenter.Options{Plain: c.flags.plain}, msg)
	}
}

// cleanOldBinary removes the binary a Windows update set aside.
func cleanOldBinary() {
	if runtime.GOOS != "windows" {
		return
	}
	if exe, err := os.Executable(); err == nil {
		if exe, err = filepath.EvalSymlinks(exe); err == nil {
			update.CleanOld(exe)
		}
	}
}
