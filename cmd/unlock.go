package cmd

import (
	"github.com/rasalas/hoist/internal/app"
	"github.com/spf13/cobra"
)

func newUnlockCmd(c *cli) *cobra.Command {
	o := &app.UnlockOptions{}
	cmd := &cobra.Command{
		Use:   "unlock",
		Short: "Remove the deploy lock a dead run left on the server",
		Long: `Show who holds the deploy lock (.hoist/lock.json) and remove it.

push, rollback, restore, edit, mark, clean and new folders hold the lock while
they inspect and change the server, and renew it while they run. A run that is
killed leaves it behind until it expires (5 minutes after its last renewal),
after which the next run takes it over. hoist unlock removes it at once.

On a terminal hoist asks first. Without one, staging and dev targets accept
--yes; LIVE targets are refused: wait for the lock to expire instead.`,
		Example: `  hoist unlock
  hoist unlock -t staging --yes`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx, stop := c.signals()
			defer stop()
			return c.human().Unlock(ctx, *o)
		},
	}
	f := cmd.Flags()
	f.BoolVarP(&o.Yes, "yes", "y", false, "skip the confirmation for staging/dev targets")
	f.BoolVar(&o.TrustHost, "trust-host-key", false, "accept and save an unknown SFTP host key")
	return cmd
}
