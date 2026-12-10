package cmd

import (
	"github.com/rasalas/hoist/internal/app"
	"github.com/rasalas/hoist/internal/ui/presenter"
	"github.com/spf13/cobra"
)

type statusOptions struct {
	app.StatusOptions
	porcelain bool
	json      bool
}

func newStatusCmd(c *cli) *cobra.Command {
	o := &statusOptions{}
	cmd := &cobra.Command{
		Use:   "status [paths...]",
		Short: "List files that changed since the deployed commit or a git ref",
		Long: `List added, modified, deleted and renamed files between the base and HEAD,
after applying ignore rules.

The base is the commit in the server's deploy marker (.hoist/deployed.json)
when there is one, so status connects to read it. Without a marker it is the
merge-base with origin/main or origin/master (falling back to local main or
master). --since, --since-date and --offline skip the connection.`,
		Example: `  hoist status
  hoist status --since v1.4.0
  hoist status --since-date 2026-11-01
  hoist status --uncommitted
  hoist status --porcelain | cut -f2`,
		RunE: func(cmd *cobra.Command, args []string) error { return c.runStatus(cmd, args, o) },
	}
	addPlanFlags(cmd, &o.Range)
	f := cmd.Flags()
	f.BoolVar(&o.porcelain, "porcelain", false, "tab-separated output for scripts: KIND<TAB>PATH[<TAB>NEW PATH]")
	f.BoolVar(&o.Offline, "offline", false, "do not connect to read the deploy marker; use the merge-base default")
	f.BoolVar(&o.json, "json", false, "print the result as JSON")
	f.BoolVar(&o.TrustHost, "trust-host-key", false, "accept and save an unknown SFTP host key")
	return cmd
}

func (c *cli) runStatus(cmd *cobra.Command, args []string, o *statusOptions) error {
	ctx, stop := c.signals()
	defer stop()
	o.Paths = args
	return c.app(presenter.Options{JSON: o.json, Porcelain: o.porcelain}).Status(ctx, o.StatusOptions)
}
