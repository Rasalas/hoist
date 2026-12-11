package cmd

import (
	"github.com/rasalas/hoist/internal/app"
	"github.com/rasalas/hoist/internal/ui/presenter"
	"github.com/spf13/cobra"
)

type getOptions struct {
	app.GetOptions
	json bool
}

func newGetCmd(c *cli) *cobra.Command {
	o := &getOptions{}
	cmd := &cobra.Command{
		Use:   "get <paths...>",
		Short: "Download files or folders from the server into the working tree",
		Long: `Copy files or folders from the server into the working tree as they are:
no git, no merge (hoist pull merges). Paths are local paths, mapped to the
server like push maps them (context/local_root to remotePath/remote_root; on
a release target, the live release and shared/).

A folder is downloaded with the target's ignore rules; a file you name is
downloaded even when they would skip it. .git, .vscode, .hoist and hoist's
own files on the server are never touched; links on the server are skipped.

hoist downloads everything first, then shows which local files it creates
and overwrites and asks. Overwriting a file whose content is in no commit
(or any file outside git) needs your yes on the question or --overwrite with
--yes. The previous local files are kept in .hoist/pulls/.

When the server's version of a deployed file differs from the deployed
commit, hoist records it like hoist pull does, so the next push expects it
there instead of reporting drift. hoist get never changes the server.`,
		Example: `  hoist get wp-content/themes/shop/style.css
  hoist get wp-content/uploads/2026
  hoist get .env --yes --overwrite
  hoist get -t staging config --json --yes`,
		Args: cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx, stop := c.signals()
			defer stop()
			o.Paths = args
			return c.app(presenter.Options{JSON: o.json}).Get(ctx, o.GetOptions)
		},
	}
	f := cmd.Flags()
	f.BoolVarP(&o.Yes, "yes", "y", false, "write without asking (local changes in no commit also need --overwrite)")
	f.BoolVar(&o.Overwrite, "overwrite", false, "overwrite local files whose changes are in no commit")
	f.BoolVar(&o.json, "json", false, "print the result as JSON")
	f.BoolVar(&o.TrustHost, "trust-host-key", false, "accept and save an unknown SFTP host key")
	return cmd
}
