package cmd

import (
	"errors"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/rasalas/hoist/internal/app"
	"github.com/rasalas/hoist/internal/demo"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

type demoOptions struct {
	demo.Options
	clock string
}

func newDemoCmd(c *cli) *cobra.Command {
	o := &demoOptions{}
	cmd := &cobra.Command{
		Use:   "demo [flags] [command [args...] | shell]",
		Short: "Try hoist on a sample project and a simulated server",
		Long: `Try hoist without a server. hoist demo shows what there is to try; enter runs
the command in a fresh sample project against a simulated server, and a menu
then offers what makes sense next in the same project.

hoist demo <command> starts with that command, in a sample project where it
has something to show: hoist demo push, hoist demo clean --ignored. The words
after demo are always a hoist command, or shell for a shell in a sample
project. demo's own flags come before them; --scenario NAME picks the sample
project by name (hoist demo --list shows where they are needed).

The commands and screens are the real ones. They connect only to the simulated
server demo.invalid and run only in the sample project, a temp folder that is
removed when you leave. Without a terminal nothing asks: hoist demo prints the
list, and hoist demo <command> runs the command and ends with its exit status.`,
		Example: `  hoist demo
  hoist demo push
  hoist demo clean --ignored
  hoist demo shell
  hoist demo --scenario drift push
  hoist demo --fast --scenario release shell`,
		Args: cobra.ArbitraryArgs,
		ValidArgsFunction: func(cmd *cobra.Command, args []string, _ string) ([]string, cobra.ShellCompDirective) {
			if len(args) > 0 {
				return nil, cobra.ShellCompDirectiveDefault
			}
			words := []string{"shell\tOpen a shell in a sample project"}
			for _, sub := range cmd.Root().Commands() {
				if _, _, ok := demo.For(sub.Name(), nil); ok {
					words = append(words, sub.Name()+"\t"+sub.Short)
				}
			}
			return words, cobra.ShellCompDirectiveNoFileComp
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			if len(args) > 0 {
				help, err := c.demoCommand(o, args)
				if err != nil || help {
					return err
				}
			}
			cmd.InheritedFlags().VisitAll(func(f *pflag.Flag) {
				if f.Changed {
					o.Globals = append(o.Globals, "--"+f.Name+"="+f.Value.String())
				}
			})
			if o.clock != "" {
				at, err := time.Parse(time.RFC3339, o.clock)
				if err != nil {
					return usagef("--clock: %v", err)
				}
				// The sample history is dated from this clock, so commit ids repeat (make screenshots).
				c.rt.Now = func() time.Time { return at }
			}
			// ctrl+c belongs to the command, shell or menu on the terminal; a
			// hangup ends the demo.
			ints := make(chan os.Signal, 1)
			signal.Notify(ints, os.Interrupt)
			defer signal.Stop(ints)
			hup, stopHup := c.notify(syscall.SIGTERM, syscall.SIGHUP)
			defer stopHup()
			o.Hangup, o.Interrupt = hup, c.signals
			return demo.Run(c.human(), o.Options)
		},
	}
	f := cmd.Flags()
	f.SetInterspersed(false) // what follows the command is the command's
	f.StringVar(&o.Scenario, "scenario", "", "sample project to use, by name")
	f.BoolVar(&o.List, "list", false, "print what there is to try and how to start it")
	f.BoolVar(&o.Fast, "fast", false, "no simulated latency (recordings, tests)")
	f.BoolVar(&o.Keep, "keep", false, "keep the sample project's folder and print its path")
	f.BoolVar(&o.NoRC, "norc", false, "start the shell without your rc files and with a plain prompt")
	f.StringVar(&o.clock, "clock", "", "set the sample project up as if it were this time (RFC 3339)")
	_ = f.MarkHidden("clock")
	_ = cmd.RegisterFlagCompletionFunc("scenario", func(*cobra.Command, []string, string) ([]string, cobra.ShellCompDirective) {
		var names []string
		for _, sc := range demo.Scenarios() {
			names = append(names, sc.Name+"\t"+sc.Summary)
		}
		return names, cobra.ShellCompDirectiveNoFileComp
	})
	return cmd
}

// demoCommand checks the words after hoist demo before a project is set up:
// shell, or a hoist command with its flags. help reports that it printed the
// command's help instead.
func (c *cli) demoCommand(o *demoOptions, args []string) (help bool, err error) {
	if args[0] == "shell" {
		if len(args) > 1 {
			return false, usagef("hoist demo shell takes no arguments; its flags come before it: hoist demo --fast shell")
		}
		o.Shell = true
		return false, nil
	}
	root := newRootCmd(c.rt)
	root.InitDefaultHelpCmd()
	target, rest, err := root.Find(args)
	if err != nil || target == root {
		if _, ok := demo.Find(args[0]); ok {
			return false, usagef("%s is a sample project, not a command: hoist demo --scenario %s, or with a command or shell after it", args[0], args[0])
		}
		return false, usagef("hoist has no command %q; hoist demo --list shows what there is to try", args[0])
	}
	name := args[0]
	if _, _, ok := demo.For(name, nil); !ok {
		return false, usagef("hoist %s does not work on a project, so there is nothing to try in a demo; run hoist %s itself", name, name)
	}
	if err := target.ParseFlags(rest); err != nil {
		if errors.Is(err, pflag.ErrHelp) {
			return true, target.Help()
		}
		for _, a := range rest {
			f, _, _ := strings.Cut(strings.TrimPrefix(a, "--"), "=")
			if d := c.cmd.Flags().Lookup(f); strings.HasPrefix(a, "--") && d != nil && target.Flags().Lookup(f) == nil {
				return false, usagef("%s belongs before the command: hoist demo %s %s", a, a, name)
			}
		}
		return false, usageErr(err)
	}
	if h := target.Flags().Lookup("help"); h != nil && h.Changed {
		return true, target.Help()
	}
	o.Args = args
	target.Flags().Visit(func(f *pflag.Flag) { o.Flags = append(o.Flags, f.Name) })
	if len(args) > 1 && target.Args != nil {
		if err := target.ValidateArgs(target.Flags().Args()); err != nil {
			return false, usageErr(err)
		}
	}
	return false, nil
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
