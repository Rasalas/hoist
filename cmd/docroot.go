package cmd

import (
	"github.com/rasalas/hoist/internal/app"
	"github.com/spf13/cobra"
)

type docrootOptions struct{ app.DocrootOptions }

func newDocrootCmd(c *cli) *cobra.Command {
	o := &docrootOptions{}
	cmd := &cobra.Command{
		Use:   "docroot [--remove-old [name]]",
		Short: "Link a fixed web folder to the live release, once",
		Long: `For hosting where the web server's folder cannot be changed: replace the
folder named by docroot (e.g. docroot = "~/public_html") by a link to
remote_root/current/public_dir, so it serves the live release and every
release after it.

Runs once, after the first release is live. The old folder is renamed to
<docroot>.hoist-old-<id> next to it, not deleted; the plan lists what it holds
that the release does not. hoist rollback <backup id> puts it back.

Confirmed like a push: on a terminal in the action row; without one, staging
and dev targets accept --yes and LIVE targets need --plan and --apply.

--remove-old deletes that folder once you no longer need it, after which the
docroot change can no longer be rolled back. hoist first compares it with
the live release (by checksum on the server) and shared/ and refuses when it
holds files found nowhere else, such as uploads never moved to shared/;
--force removes them too. Only a person confirms it, by typing the folder's
name: no --yes, --plan or --apply, and no run without a terminal. With
several folders set aside, name the one to remove.`,
		Example: `  hoist docroot
  hoist docroot -t staging --yes
  hoist docroot --plan && hoist docroot --apply 3f9c2a1b
  hoist docroot --remove-old`,
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx, stop := c.signals()
			defer stop()
			o.Changed = changedFlags(cmd)
			if len(args) == 1 {
				o.Name = args[0]
			}
			return c.human().Docroot(ctx, o.DocrootOptions)
		},
	}
	f := cmd.Flags()
	f.BoolVar(&o.RemoveOld, "remove-old", false, "delete the folder hoist docroot set aside, for good")
	f.BoolVar(&o.Force, "force", false, "with --remove-old: remove it although it holds files found nowhere else")
	f.BoolVarP(&o.Yes, "yes", "y", false, "skip the confirmation for staging/dev targets")
	f.BoolVar(&o.TrustHost, "trust-host-key", false, "accept and save an unknown SSH host key")
	addPlanApplyFlags(cmd, &o.Plan, &o.Apply)
	return cmd
}
