package cmd

import (
	"github.com/rasalas/hoist/internal/app"
	"github.com/rasalas/hoist/internal/ui/presenter"
	"github.com/spf13/cobra"
)

func newTaskCmd(c *cli) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "task",
		Short: "Run tasks on the server outside a deploy",
	}
	cmd.AddCommand(newTaskRunCmd(c))
	return cmd
}

type taskRunOptions struct {
	app.TaskRunOptions
	json bool
}

func newTaskRunCmd(c *cli) *cobra.Command {
	o := &taskRunOptions{}
	cmd := &cobra.Command{
		Use:   "run <task>",
		Short: "Run one task on the server",
		Long: `Run a built-in task (laravel:migrate, opcache:reset, …) or one defined under
[tasks.NAME] on the server, outside a deploy. Needs protocol = "ssh".

On a release target the task runs in the live release (remote_root/current),
on a filephase target in remote_root. It holds the deploy lock, streams its
output like a push and logs it, secrets redacted, to .hoist/logs/. A failed
task exits with 4: what it changed stays.

The run is confirmed like a push: on a terminal in the action row; without
one, staging and dev targets accept --yes and LIVE targets need --plan and
--apply. Tasks marked destructive say so in the question.`,
		Example: `  hoist task run laravel:migrate
  hoist task run cache:clear -t staging --yes
  hoist task run laravel:migrate --plan && hoist task run --apply 3f9c2a1b`,
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx, stop := c.signals()
			defer stop()
			if len(args) == 1 {
				o.Name = args[0]
			}
			if o.Name == "" && o.Apply == "" {
				return usagef("hoist task run needs the name of a task")
			}
			o.Changed = changedFlags(cmd)
			return c.app(presenter.Options{JSON: o.json}).TaskRun(ctx, o.TaskRunOptions)
		},
	}
	f := cmd.Flags()
	f.BoolVarP(&o.Yes, "yes", "y", false, "skip the confirmation for staging/dev targets")
	f.BoolVar(&o.TrustHost, "trust-host-key", false, "accept and save an unknown SSH host key")
	f.BoolVar(&o.json, "json", false, "print the result as JSON (no prompts, no TUI)")
	addPlanApplyFlags(cmd, &o.Plan, &o.Apply)
	return cmd
}
