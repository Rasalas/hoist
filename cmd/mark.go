package cmd

import (
	"github.com/rasalas/hoist/internal/app"
	"github.com/rasalas/hoist/internal/ui/presenter"
	"github.com/spf13/cobra"
)

type markOptions struct {
	app.MarkOptions
	json bool
}

func newMarkCmd(c *cli) *cobra.Command {
	o := &markOptions{}
	cmd := &cobra.Command{
		Use:   "mark [commit]",
		Short: "Record a commit as deployed once the server matches it",
		Long: `Write the deploy marker for a commit (default HEAD) without uploading
anything, for a server that was deployed by other means. hoist first compares
every file of the commit with the server, like hoist verify, and writes the
marker only when all of them match; a mismatch exits 3.

--force writes the marker anyway after confirmation; the marker then says
"mark": "forced". The marker write is backed up, so hoist rollback puts the
previous marker back. Confirmation works like push: a LIVE target without a
terminal needs --plan and --apply.`,
		Example: `  hoist mark
  hoist mark v1.4.0
  hoist mark --plan --json && hoist mark --apply 3f9c2a1b
  hoist mark -t staging --yes`,
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error { return c.runMark(cmd, args, o) },
	}
	f := cmd.Flags()
	f.BoolVarP(&o.Yes, "yes", "y", false, "skip the confirmation for staging/dev targets")
	f.BoolVar(&o.Force, "force", false, "write the marker even when files do not match")
	f.BoolVar(&o.TrustHost, "trust-host-key", false, "accept and save an unknown SFTP host key")
	f.BoolVar(&o.json, "json", false, "print the result as JSON (no prompts)")
	addPlanApplyFlags(cmd, &o.Plan, &o.Apply)
	return cmd
}

func (c *cli) runMark(cmd *cobra.Command, args []string, o *markOptions) error {
	ctx, stop := c.signals()
	defer stop()
	if len(args) == 1 {
		o.Commit = args[0]
	}
	o.Changed = changedFlags(cmd)
	return c.app(presenter.Options{JSON: o.json}).Mark(ctx, o.MarkOptions)
}
