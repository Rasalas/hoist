package cmd

import (
	"github.com/rasalas/hoist/internal/app"
	"github.com/rasalas/hoist/internal/ui/presenter"
	"github.com/spf13/cobra"
)

type rollbackOptions struct {
	app.RollbackOptions
	confirmHost string
	json        bool
}

func newRollbackCmd(c *cli) *cobra.Command {
	o := &rollbackOptions{}
	cmd := &cobra.Command{
		Use:   "rollback [backup-id]",
		Short: "Undo a push from its backup in .hoist/backups",
		Long: `Put back the server files a push replaced or deleted, remove the files it
created and restore the previous deploy marker. Without an id, hoist picks the
newest completed push or hoist edit to the target that was not rolled back yet,
so repeated rollbacks walk back through the history.

A rollback is checked and confirmed like a push: hoist first compares the
server with what the push wrote and stops (exit 3) if files changed since,
unless --force is given. The rollback makes its own backup, so it can be
undone with hoist rollback <its id>.`,
		Example: `  hoist rollback --list
  hoist rollback
  hoist rollback 20261210T093000Z-production
  hoist rollback --plan --json && hoist rollback --apply 3f9c2a1b
  hoist rollback -t staging --yes --json`,
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error { return c.runRollback(cmd, args, o) },
	}
	f := cmd.Flags()
	f.BoolVar(&o.List, "list", false, "list backups instead of rolling back")
	f.BoolVarP(&o.DryRun, "dry-run", "n", false, "show what would be restored without connecting")
	f.BoolVarP(&o.Yes, "yes", "y", false, "skip the confirmation for staging/dev targets")
	f.StringVar(&o.confirmHost, "confirm-host", "", "removed; use --plan and --apply")
	_ = f.MarkHidden("confirm-host")
	f.BoolVar(&o.TrustHost, "trust-host-key", false, "accept and save an unknown SFTP host key")
	f.BoolVar(&o.Force, "force", false, "roll back even when files changed on the server since the push")
	f.BoolVar(&o.ShowDiff, "show-diff", false, "print a unified diff for files changed on the server")
	f.BoolVar(&o.json, "json", false, "print the result as JSON (no prompts, no TUI)")
	addPlanApplyFlags(cmd, &o.Plan, &o.Apply)
	return cmd
}

func (c *cli) runRollback(cmd *cobra.Command, args []string, o *rollbackOptions) error {
	if err := confirmHostRemoved("rollback", o.confirmHost); err != nil {
		return err
	}
	ctx, stop := c.signals()
	defer stop()
	if len(args) == 1 {
		o.Backup = args[0]
	}
	o.Changed = changedFlags(cmd)
	return c.app(presenter.Options{JSON: o.json}).Rollback(ctx, o.RollbackOptions)
}
