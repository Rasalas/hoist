package cmd

import (
	"errors"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/mattn/go-isatty"
	"github.com/rasalas/hoist/internal/app"
	"github.com/rasalas/hoist/internal/remote"
	"github.com/rasalas/hoist/internal/term"
	"github.com/rasalas/hoist/internal/ui/prompt"
	"github.com/rasalas/hoist/internal/ui/tui"
	"github.com/spf13/cobra"
)

// Version is set at build time by goreleaser.
var Version = "0.1.0-dev"

// cli is one invocation of hoist: the runtime it was given, the global
// flags and the audience they select. Commands get it from their constructor.
type cli struct {
	rt    *app.Runtime
	flags struct {
		target string
		config string
		plain  bool
	}
	ui struct {
		styled      bool // stdout is a terminal and --plain is off
		interactive bool // styled and stdin is a terminal: TUIs and prompts allowed
		stdinTTY    bool
	}
	jsonW io.Writer // set by --json: the document goes here, human output to stderr
}

// newRootCmd builds the command tree for one run.
func newRootCmd(rt *app.Runtime) *cobra.Command {
	c := &cli{rt: rt}
	root := &cobra.Command{
		Use:   "hoist",
		Short: "Deploy git changes to FTP, FTPS and SFTP servers",
		Long: `hoist uploads the files that changed in git to a web server you can only
reach over FTP, FTPS or SFTP. It reads .hoist/config.toml or an existing
.vscode/sftp.json, shows what will change, asks before touching the server,
and can browse the remote side.`,
		SilenceUsage:  true,
		SilenceErrors: true,
		Version:       Version,
		PersistentPreRun: func(cmd *cobra.Command, args []string) {
			c.ui.stdinTTY = rt.StdinTTY
			c.ui.styled = rt.StdoutTTY && !c.flags.plain && rt.Getenv("TERM") != "dumb"
			c.ui.interactive = c.ui.styled && c.ui.stdinTTY
			term.W, term.E = rt.Stdout, rt.Stderr
			term.Setup(!c.ui.styled)
			if !rt.StdoutTTY {
				term.Width = 0
			}
		},
	}
	pf := root.PersistentFlags()
	pf.StringVarP(&c.flags.target, "target", "t", "", "target name from the config (default: the default or only target)")
	pf.StringVarP(&c.flags.config, "config", "c", "", "config file (default: .hoist/config.toml or .vscode/sftp.json, searched upward)")
	pf.BoolVar(&c.flags.plain, "plain", false, "plain output without colors or TUI")
	root.SetFlagErrorFunc(func(_ *cobra.Command, err error) error { return usageErr(err) })
	root.SetOut(rt.Stdout)
	root.SetErr(rt.Stderr)
	root.AddCommand(newStatusCmd(c), newPushCmd(c), newRollbackCmd(c), newMarkCmd(c), newVerifyCmd(c), newRestoreCmd(c),
		newBackupCmd(c), newCleanCmd(c), newEditCmd(c), newInitCmd(c), newLsCmd(c), newBrowseCmd(c))
	return root
}

// systemRuntime is the runtime of a real process.
func systemRuntime() *app.Runtime {
	isTerm := func(f *os.File) bool { return isatty.IsTerminal(f.Fd()) || isatty.IsCygwinTerminal(f.Fd()) }
	wd, _ := os.Getwd()
	return &app.Runtime{Stdout: os.Stdout, Stderr: os.Stderr, Dir: wd, Getenv: os.Getenv,
		StdinTTY: isTerm(os.Stdin), StdoutTTY: isTerm(os.Stdout), Dial: remote.Dial, Now: time.Now,
		Line: prompt.Line, YesNo: prompt.YesNo}
}

// Exit codes.
const (
	exitOK           = 0
	exitFailure      = 1   // transfer, connection or auth errors; the server is unchanged or fully restored
	exitUsage        = 2   // config, git range or missing confirmation
	exitDrift        = 3   // server files differ from what hoist expected (push/rollback stopped, verify mismatch)
	exitInconsistent = 4   // a late failure could not be undone; the server holds a mix of old and new files
	exitAbort        = 130 // user aborted
)

type exitError struct {
	code int
	err  error // nil when the message was already printed
}

func (e *exitError) Error() string {
	if e.err == nil {
		return fmt.Sprintf("exit %d", e.code)
	}
	return e.err.Error()
}

func (e *exitError) Unwrap() error { return e.err }

func usageErr(err error) error        { return &exitError{code: exitUsage, err: err} }
func failure(err error) error         { return &exitError{code: exitFailure, err: err} }
func silentExit(code int) error       { return &exitError{code: code} }
func usagef(f string, a ...any) error { return usageErr(fmt.Errorf(f, a...)) }

// aborted reports whether err comes from ctrl+c or esc at a prompt.
func aborted(err error) bool {
	return errors.Is(err, prompt.ErrInterrupted) || errors.Is(err, tui.ErrCancelled)
}

// exitCodeOf maps an error returned by a command to its exit code.
func exitCodeOf(err error) int {
	var ee *exitError
	switch {
	case err == nil:
		return exitOK
	case aborted(err):
		return exitAbort
	case errors.As(err, &ee):
		return ee.code
	}
	return exitFailure
}

// Execute runs the root command.
func Execute() {
	rt := systemRuntime()
	err := newRootCmd(rt).Execute()
	if err == nil {
		return
	}
	code := exitCodeOf(err)
	var ee *exitError
	switch {
	case aborted(err):
		fmt.Fprintln(term.E, "Aborted; nothing changed.")
	case errors.As(err, &ee) && ee.err == nil:
	default:
		term.Fail(err.Error())
	}
	os.Exit(code)
}
