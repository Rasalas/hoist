package cmd

import (
	"github.com/rasalas/hoist/internal/app"
	"github.com/spf13/cobra"
)

type cleanOptions struct{ app.CleanOptions }

func newCleanCmd(c *cli) *cobra.Command {
	o := &cleanOptions{}
	cmd := &cobra.Command{
		Use:   "clean [remote-dir]",
		Short: "Remove temp files that interrupted runs left on the server",
		Long: `Find and remove files named .NAME.hoist-ID.tmp and .NAME.hoist-ID.tmp.bak
below the remote root, or below remote-dir (relative to the remote root).
They are left behind when a connection drops mid-upload. Directories that are
never deployed (ignored, e.g. uploads or cache) are not searched unless named.
Single-use OPcache scripts (hoist-opcache-<id>.php) an interrupted run left in
the web root are leftovers too.

On a release target hoist clean also finds staging folders
(releases/<id>.hoist-staging) with their records, temp current links, temp
files in shared/ and .hoist/. --prune also removes the oldest releases beyond
keep_releases, never the live one; they cannot be switched back to afterwards.
The folder hoist docroot set aside stays and is listed as kept; --old-docroot
removes it too, after which hoist rollback of the docroot change cannot put
it back.

Removing is confirmed like a push: on a terminal in the action row; without
one, staging and dev targets accept --yes and LIVE targets need --plan and
--apply.`,
		Example: `  hoist clean --dry-run
  hoist clean -t staging --yes
  hoist clean --plan && hoist clean --apply 3f9c2a1b
  hoist clean wp-content/themes
  hoist clean --prune
  hoist clean --old-docroot`,
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error { return c.runClean(cmd, args, o) },
	}
	f := cmd.Flags()
	f.BoolVarP(&o.Yes, "yes", "y", false, "skip the confirmation for staging/dev targets")
	f.BoolVarP(&o.DryRun, "dry-run", "n", false, "only list the files")
	f.BoolVar(&o.TrustHost, "trust-host-key", false, "accept and save an unknown SFTP host key")
	f.BoolVar(&o.Prune, "prune", false, "release targets: also remove releases beyond keep_releases")
	f.BoolVar(&o.OldDocroot, "old-docroot", false, "release targets: also remove the web folder hoist docroot set aside")
	addPlanApplyFlags(cmd, &o.Plan, &o.Apply)
	return cmd
}

func (c *cli) runClean(cmd *cobra.Command, args []string, o *cleanOptions) error {
	ctx, stop := signals()
	defer stop()
	if len(args) == 1 {
		o.Dir = args[0]
	}
	o.Changed = changedFlags(cmd)
	return c.human().Clean(ctx, o.CleanOptions)
}
