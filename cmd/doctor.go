package cmd

import (
	"github.com/rasalas/hoist/internal/app"
	"github.com/rasalas/hoist/internal/ui/presenter"
	"github.com/spf13/cobra"
)

func newDoctorCmd(c *cli) *cobra.Command {
	o := &app.DoctorOptions{}
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "doctor",
		Short: "Check that the site does not serve .hoist/ or risky files",
		Long: `Fetch the target's url over HTTP(S) and check that the site does not serve
what should stay private: .hoist/deployed.json and .hoist/includes.json, and
risky files that are on the server (database dumps, .env files, archives, logs,
keys; see README). doctor reads the server to find them and changes nothing.

It fetches only URLs below the target's url and does not follow redirects.
A file counts as exposed when the site answers with its content (exit 3);
403, 404 and redirects count as protected. Set url in the target first:

  [targets.production]
  url = "https://example.com"`,
		Example: `  hoist doctor
  hoist doctor -t staging --json`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx, stop := c.signals()
			defer stop()
			return c.app(presenter.Options{JSON: asJSON}).Doctor(ctx, *o)
		},
	}
	f := cmd.Flags()
	f.BoolVar(&o.TrustHost, "trust-host-key", false, "accept and save an unknown SFTP host key")
	f.BoolVar(&asJSON, "json", false, "print the result as JSON")
	return cmd
}
