package cmd

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/mattn/go-isatty"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
	xterm "golang.org/x/term"

	"github.com/rasalas/hoist/internal/app"
	"github.com/rasalas/hoist/internal/demo"
	"github.com/rasalas/hoist/internal/proctree"
	"github.com/rasalas/hoist/internal/remote"
	"github.com/rasalas/hoist/internal/secret"
	"github.com/rasalas/hoist/internal/ui/console"
	"github.com/rasalas/hoist/internal/ui/presenter"
	"github.com/rasalas/hoist/internal/ui/prompt"
	"github.com/rasalas/hoist/internal/version"
)

// cli is one invocation of hoist: the runtime it was given and the global
// flags. Commands get it from their constructor and build an app.App per run.
type cli struct {
	rt    *app.Runtime
	flags struct {
		target string
		config string
		plain  bool
	}
	ready bool           // flags are parsed
	cmd   *cobra.Command // the command that runs
	// caught is the first signal that cancelled a run.
	caught atomic.Pointer[os.Signal]
	// demo is the hoist demo session HOIST_DEMO names; demoErr a broken one.
	demo    *demo.Session
	demoErr error
	// update is the daily check for a newer release, nil when off.
	update *app.UpdateCheck
}

// newRootCmd builds the command tree for one run.
func newRootCmd(rt *app.Runtime) *cobra.Command {
	_, root := newCLI(rt)
	return root
}

func newCLI(rt *app.Runtime) (*cli, *cobra.Command) {
	c := &cli{rt: rt}
	c.demo, c.demoErr = demo.Attach(rt)
	root := &cobra.Command{
		Use:   "hoist",
		Short: "Deploy git changes to FTP, FTPS, SFTP and SSH servers",
		Long: `hoist uploads the files that changed in git to a web server you reach over
FTP, FTPS, SFTP or SSH. It reads .hoist/config.toml or an existing
.vscode/sftp.json, shows what will change, checks the server for edits made
there, backs up what it replaces and asks before touching the server. Every
push can be rolled back. On SSH targets it deploys release folders and runs
tasks around the switch.`,
		SilenceUsage:  true,
		SilenceErrors: true,
		Version:       version.Get().Version,
		PersistentPreRunE: func(cmd *cobra.Command, _ []string) error {
			c.ready, c.cmd = true, cmd
			if err := c.demoGuard(cmd); err != nil {
				return err
			}
			c.startUpdateCheck(cmd)
			return nil
		},
	}
	pf := root.PersistentFlags()
	pf.StringVarP(&c.flags.target, "target", "t", "", "target name from the config (default: the default or only target)")
	pf.StringVarP(&c.flags.config, "config", "c", "", "config file (default: .hoist/config.toml or .vscode/sftp.json, searched upward)")
	pf.BoolVar(&c.flags.plain, "plain", false, "plain output without colors or TUI")
	root.SetVersionTemplate(strings.ReplaceAll(version.Get().String(), "{{", "{{`{{`}}"))
	root.SetFlagErrorFunc(func(_ *cobra.Command, err error) error { return usageErr(err) })
	root.SetOut(rt.Stdout)
	root.SetErr(rt.Stderr)
	root.AddCommand(newStatusCmd(c), newPushCmd(c), newRollbackCmd(c), newMarkCmd(c), newVerifyCmd(c), newPullCmd(c), newGetCmd(c), newRestoreCmd(c),
		newBackupCmd(c), newCleanCmd(c), newUnlockCmd(c), newDoctorCmd(c), newEditCmd(c), newInitCmd(c), newLsCmd(c), newBrowseCmd(c), newTaskCmd(c), newDocrootCmd(c), newDemoCmd(c), newVersionCmd(c), newUpdateCmd(c))
	return c, root
}

// app wires one run: the presenter for the audience and the global flags.
func (c *cli) app(o presenter.Options) *app.App {
	o.Plain = c.flags.plain
	out, ask := presenter.New(c.rt, o)
	yes := false
	if c.cmd != nil {
		if f := c.cmd.Flags().Lookup("yes"); f != nil {
			yes = f.Value.String() == "true"
		}
	}
	return &app.App{RT: c.rt, Out: out, Ask: ask, TargetName: c.flags.target, ConfigPath: c.flags.config,
		Interactive: presenter.AudienceOf(c.rt, o).Interactive, Yes: yes}
}

// human is the presenter of commands without --json.
func (c *cli) human() *app.App { return c.app(presenter.Options{}) }

// signals cancels the context on ctrl+c, SIGTERM and SIGHUP (a closed
// terminal) and remembers the signal for the exit status.
func (c *cli) signals() (context.Context, context.CancelFunc) {
	return c.notify(os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
}

// notify cancels the context on the first of sig. With SIGHUP among them, a
// terminal that goes away without one (Runtime.TerminalGone) counts as one.
func (c *cli) notify(sig ...os.Signal) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancel(context.Background())
	ch := make(chan os.Signal, 1)
	signal.Notify(ch, sig...)
	done := make(chan struct{})
	var gone <-chan struct{}
	if c.rt.TerminalGone != nil && slices.Contains(sig, os.Signal(syscall.SIGHUP)) {
		gone = c.rt.TerminalGone(done)
	}
	exited := make(chan struct{})
	go func() {
		defer close(exited)
		var s os.Signal
		select {
		case s = <-ch:
		case <-gone:
			s = syscall.SIGHUP
		case <-done:
			// The run may have ended because of the hangup before this saw it.
			select {
			case s = <-ch:
			case <-gone:
				s = syscall.SIGHUP
			default:
				return
			}
		}
		s = hangupOf(runtime.GOOS, s)
		c.caught.CompareAndSwap(nil, &s)
		cancel()
		if s == syscall.SIGHUP && c.rt.HangupExit != nil {
			exit := c.rt.HangupExit
			time.AfterFunc(c.rt.HangupDeadline, func() { exit(128 + int(syscall.SIGHUP)) })
		}
	}()
	return ctx, func() {
		close(done)
		<-exited
		signal.Stop(ch)
		cancel()
	}
}

// hangupOf is the signal a run ends with: on Windows, SIGTERM means the
// console was closed (CTRL_CLOSE_EVENT), logged off or shut down.
func hangupOf(goos string, s os.Signal) os.Signal {
	if goos == "windows" && s == syscall.SIGTERM {
		return syscall.SIGHUP
	}
	return s
}

// exitStatus is the process exit status of a command's error: an abort
// caused by SIGHUP or SIGTERM exits 128 + the signal, as shells report it.
func exitStatus(err error, caught os.Signal) int {
	code := exitCodeOf(err)
	if s, ok := caught.(syscall.Signal); ok && code == exitAbort && s != syscall.SIGINT {
		return 128 + int(s)
	}
	return code
}

// changedFlags lists the flags given on the command line besides the ones
// --apply accepts.
func changedFlags(cmd *cobra.Command, allowed ...string) []string {
	ok := map[string]bool{"apply": true, "json": true, "target": true, "config": true, "plain": true, "trust-host-key": true}
	for _, a := range allowed {
		ok[a] = true
	}
	var bad []string
	cmd.Flags().VisitAll(func(f *pflag.Flag) {
		if f.Changed && !ok[f.Name] {
			bad = append(bad, f.Name)
		}
	})
	return bad
}

func addPlanApplyFlags(c *cobra.Command, plan *bool, apply *string) {
	f := c.Flags()
	f.BoolVar(plan, "plan", false, "check the server, print the plan and save it with a plan id; change nothing")
	f.StringVar(apply, "apply", "", "run the saved plan with this id; refuses if anything changed since")
}

func addPlanFlags(c *cobra.Command, r *app.Range) {
	f := c.Flags()
	f.StringVar(&r.Since, "since", "", "git ref to compare HEAD with, or \"remote\" for the commit in the server's deploy marker")
	f.StringVar(&r.SinceDate, "since-date", "", "compare with the last commit on this branch before DATE (e.g. 2026-11-01 or \"2 weeks ago\")")
	f.BoolVarP(&r.Uncommitted, "uncommitted", "u", false, "include staged, unstaged and untracked files")
	f.BoolVar(&r.All, "all", false, "every deployable file below the local root, not just changes")
}

// confirmHostRemoved answers the flag that hoist no longer has.
func confirmHostRemoved(command, value string) error {
	if value == "" {
		return nil
	}
	return usagef("--confirm-host was removed: hoist no longer asks for the host name.\n"+
		"On a terminal, confirm in the action row. Without one, save the plan and apply it:\n"+
		"  hoist %s --plan\n  hoist %s --apply <plan id>", command, command)
}

// systemRuntime is the runtime of a real process.
func systemRuntime() *app.Runtime {
	isTerm := func(f *os.File) bool { return isatty.IsTerminal(f.Fd()) || isatty.IsCygwinTerminal(f.Fd()) }
	wd, _ := os.Getwd()
	rt := &app.Runtime{Stdout: os.Stdout, Stderr: os.Stderr, Dir: wd, LookupEnv: os.LookupEnv,
		StdinTTY: isTerm(os.Stdin), StdoutTTY: isTerm(os.Stdout), Dial: remote.Dial, Now: time.Now,
		Size: func() (int, int) {
			w, h, err := xterm.GetSize(int(os.Stdout.Fd()))
			if err != nil {
				return 0, 0
			}
			return w, h
		},
		Line: prompt.Line, YesNo: prompt.YesNo, Secrets: prompt.Terminal{}, SecretStore: secret.PlatformStore(),
		Version: version.Get().Short(), Release: version.Get().Release,
		Attached: func(c *exec.Cmd) error {
			c.Stdin, c.Stdout, c.Stderr = os.Stdin, os.Stdout, os.Stderr
			tree, err := proctree.Start(c, false)
			if err != nil {
				return err
			}
			defer tree.Close() // on Windows, what the program left running ends with it
			return c.Wait()
		},
		TerminalGone: console.Gone}
	if runtime.GOOS == "windows" {
		// Windows kills a process 5 seconds after its console closed, ConPTY maybe never.
		rt.HangupExit, rt.HangupDeadline = os.Exit, 4*time.Second
	}
	return rt
}

// Exit codes (AGENTS.md); app defines them.
const (
	exitOK           = app.ExitOK
	exitFailure      = app.ExitFailure
	exitUsage        = app.ExitUsage
	exitDrift        = app.ExitDrift
	exitInconsistent = app.ExitInconsistent
	exitAbort        = app.ExitAbort
)

func usageErr(err error) error        { return app.Usage(err) }
func usagef(f string, a ...any) error { return app.Usagef(f, a...) }

// exitCodeOf maps an error returned by a command to its exit code.
func exitCodeOf(err error) int { return app.ExitCode(err) }

// Execute runs the root command.
func Execute() {
	cleanOldBinary()
	rt := systemRuntime()
	c, root := newCLI(rt)
	err := root.Execute()
	c.updateNotice(err, 300*time.Millisecond)
	if err == nil {
		return
	}
	os.Exit(c.exit(err))
}

// exit reports a command's error and returns the process exit status.
func (c *cli) exit(err error) int {
	var ee *app.ExitError
	switch {
	case app.Aborted(err):
		fmt.Fprintln(c.rt.Stderr, "Aborted; nothing changed.")
	case errors.As(err, &ee) && ee.Err == nil:
	default:
		text, lines := app.Explain(err)
		presenter.Failure(c.rt, presenter.Options{Plain: c.flags.plain || !c.ready}, text, lines...)
	}
	var caught os.Signal
	if s := c.caught.Load(); s != nil {
		caught = *s
	}
	return exitStatus(err, caught)
}
