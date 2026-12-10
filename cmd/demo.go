package cmd

import (
	"syscall"
	"time"

	"github.com/rasalas/hoist/internal/app"
	"github.com/rasalas/hoist/internal/demo"
	"github.com/spf13/cobra"
)

type demoOptions struct {
	demo.Options
	list  bool
	clock string
}

func newDemoCmd(c *cli) *cobra.Command {
	o := &demoOptions{}
	cmd := &cobra.Command{
		Use:   "demo [scenario]",
		Short: "Try hoist on a sample project and a simulated server",
		Long: `Set up a throwaway sample project and a simulated server in a temp folder,
prepared for one scenario, and start a shell in that project. Every hoist
command in that shell works against the simulated server demo.invalid and
refuses any other target; nothing reaches the network. The server's state
lasts for the whole shell, so push, status, rollback, browse and pull can
follow each other. exit leaves the shell and removes the folder.

Without a scenario, hoist demo lists them.`,
		Example: `  hoist demo
  hoist demo push
  hoist demo release --fast
  hoist demo drift --keep`,
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if len(args) == 1 && !o.list {
				o.Scenario = args[0]
			}
			if o.clock != "" {
				at, err := time.Parse(time.RFC3339, o.clock)
				if err != nil {
					return usagef("--clock: %v", err)
				}
				// The sample history is dated from this clock, so commit ids repeat (make screenshots).
				c.rt.Now = func() time.Time { return at }
			}
			ctx, stop := c.signals()
			defer stop()
			// ctrl+c belongs to the commands in the shell; a hangup ends the shell.
			hup, stopHup := c.notify(syscall.SIGTERM, syscall.SIGHUP)
			defer stopHup()
			o.Hangup = hup
			return demo.Run(ctx, c.human(), o.Options)
		},
	}
	f := cmd.Flags()
	f.BoolVar(&o.list, "list", false, "list the scenarios")
	f.BoolVar(&o.Fast, "fast", false, "no simulated latency (recordings, tests)")
	f.BoolVar(&o.Keep, "keep", false, "keep the demo folder after the shell ends and print its path")
	f.BoolVar(&o.NoRC, "norc", false, "start the shell without your rc files and with a plain prompt")
	f.StringVar(&o.clock, "clock", "", "set the sample project up as if it were this time (RFC 3339)")
	_ = f.MarkHidden("clock")
	return cmd
}

// demoGuard keeps a demo shell inside its sample project: other folders and
// config files are refused before a command runs.
func (c *cli) demoGuard(cmd *cobra.Command) error {
	switch cmd.Name() {
	case "demo", "help", "completion", "__complete", "version":
		return nil
	}
	if c.demoErr != nil {
		return usageErr(c.demoErr)
	}
	if c.demo == nil {
		return nil
	}
	if cmd.Name() == "update" {
		return usagef("hoist update is not available in the demo; exit the demo shell first")
	}
	cfg := c.flags.config
	if cfg != "" {
		cfg = (&app.App{RT: c.rt}).AbsPath(cfg)
	}
	if err := c.demo.Allows(c.rt.Dir, cfg); err != nil {
		return usageErr(err)
	}
	return nil
}
