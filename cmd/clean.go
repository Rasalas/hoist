package cmd

import (
	"github.com/rasalas/hoist/internal/app"
	"github.com/rasalas/hoist/internal/ui/presenter"
	"github.com/spf13/cobra"
)

type cleanOptions struct {
	app.CleanOptions
	json bool
}

func newCleanCmd(c *cli) *cobra.Command {
	o := &cleanOptions{}
	cmd := &cobra.Command{
		Use:   "clean [remote-dir] | clean --ignored [paths...]",
		Short: "Remove temp files of interrupted runs, or files the target ignores",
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
The folder hoist docroot set aside stays and is listed as kept; only hoist
docroot --remove-old removes it.

--ignored removes ignored copies instead: files that are tracked in git, that
the target's own ignore patterns exclude, and that an earlier push left on the
server (hoist verify --extra lists them). Files git does not know (.env,
uploads, logs) and files only .gitignore excludes are never touched. Every copy
is backed up and compared with git first: one that no commit contains counts as
edited on the server and stops the run like any drift. hoist rollback puts the
files back. Files that are no longer in git start deselected; only a person
removes them, on their own row. Paths below the remote root limit the search.

Removing is confirmed like a push: on a terminal in the action row; without
one, staging and dev targets accept --yes and LIVE targets need --plan and
--apply.`,
		Example: `  hoist clean --dry-run
  hoist clean -t staging --yes
  hoist clean --plan && hoist clean --apply 3f9c2a1b
  hoist clean wp-content/themes
  hoist clean --prune
  hoist clean --ignored
  hoist clean --ignored docs docker --plan`,
		RunE: func(cmd *cobra.Command, args []string) error { return c.runClean(cmd, args, o) },
	}
	f := cmd.Flags()
	f.BoolVarP(&o.Yes, "yes", "y", false, "skip the confirmation for staging/dev targets")
	f.BoolVarP(&o.DryRun, "dry-run", "n", false, "only list the files")
	f.BoolVar(&o.TrustHost, "trust-host-key", false, "accept and save an unknown SFTP host key")
	f.BoolVar(&o.Prune, "prune", false, "release targets: also remove releases beyond keep_releases")
	f.BoolVar(&o.Ignored, "ignored", false, "remove files from git that the target's ignore patterns exclude and the server still has")
	f.BoolVar(&o.Force, "force", false, "with --ignored: remove files that were edited on the server too")
	f.BoolVar(&o.ShowDiff, "show-diff", false, "with --ignored: show what was edited on the server")
	f.BoolVar(&o.AllowMassDelete, "allow-mass-delete", false, "with --ignored: confirm more deletes than the target's limit")
	f.BoolVar(&o.json, "json", false, "with --ignored: print the result as JSON")
	addPlanApplyFlags(cmd, &o.Plan, &o.Apply)
	return cmd
}

func (c *cli) runClean(cmd *cobra.Command, args []string, o *cleanOptions) error {
	ctx, stop := c.signals()
	defer stop()
	o.Changed = changedFlags(cmd, "ignored")
	if o.Ignored {
		o.Paths = args
		return c.app(presenter.Options{JSON: o.json}).Clean(ctx, o.CleanOptions)
	}
	for _, name := range []string{"force", "show-diff", "allow-mass-delete", "json"} {
		if cmd.Flags().Changed(name) {
			return usagef("--%s works with hoist clean --ignored only", name)
		}
	}
	if len(args) > 1 {
		return usagef("hoist clean takes one folder; several paths work with --ignored")
	}
	if len(args) == 1 {
		o.Dir = args[0]
	}
	return c.human().Clean(ctx, o.CleanOptions)
}
