package cmd

import (
	"github.com/rasalas/hoist/internal/app"
	"github.com/rasalas/hoist/internal/ui/presenter"
	"github.com/spf13/cobra"
)

type pullOptions struct {
	app.PullOptions
	json bool
}

func newPullCmd(c *cli) *cobra.Command {
	o := &pullOptions{}
	cmd := &cobra.Command{
		Use:   "pull [paths...]",
		Short: "Merge changes made on the server into the working tree",
		Long: `Bring changes someone made directly on the server into your local files with
a three-way merge: the file at the deployed commit (the deploy marker) is the
base, your working-tree file is one side, the server's file the other.

A clean merge updates the local file. A conflict writes git's conflict markers
(local / deployed <commit> / server) into it. Before a file is written, the
previous local copy is kept in .hoist/pulls/. Binary and minified files are
never merged: --theirs takes the server's version, --ours keeps yours.

After a conflict, resolve the markers in the file, or run pull again with
--theirs for the server's version or --ours for your file from before the
conflict. Both keep the file they replace in .hoist/pulls/ and say so when you
edited it since. A push refuses the file until its markers are gone.

Without arguments pull finds the tracked files whose server copy differs from
the deployed commit, the way verify compares. With paths it handles exactly
those; a file that exists only on the server is written only when named.

hoist records the server content it merged, so the next push expects it
there instead of reporting drift, and uploads the merged file. Pull never
changes the server.

Exit code 0 means everything merged, 3 means files need resolving.`,
		Example: `  hoist pull
  hoist pull wp-content/themes/shop/style.css
  hoist pull --theirs assets/logo.png
  hoist pull --ours                    # after a conflict: your version again
  hoist pull -t staging --json`,
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx, stop := c.signals()
			defer stop()
			o.Paths = args
			return c.app(presenter.Options{JSON: o.json}).Pull(ctx, o.PullOptions)
		},
	}
	f := cmd.Flags()
	f.BoolVar(&o.Theirs, "theirs", false, "take the server's version instead of merging")
	f.BoolVar(&o.Ours, "ours", false, "keep the local version and record the server's as seen")
	f.BoolVar(&o.json, "json", false, "print the result as JSON")
	f.BoolVar(&o.TrustHost, "trust-host-key", false, "accept and save an unknown SFTP host key")
	return cmd
}
