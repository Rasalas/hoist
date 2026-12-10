package cmd

import (
	"errors"
	"fmt"
	"os"

	"github.com/mattn/go-isatty"
	"github.com/rasalas/hoist/internal/term"
	"github.com/rasalas/hoist/internal/ui/prompt"
	"github.com/rasalas/hoist/internal/ui/tui"
	"github.com/spf13/cobra"
)

// Version is set at build time by goreleaser.
var Version = "0.1.0-dev"

// isTerminal is swapped in tests so they never prompt.
var isTerminal = func(fd uintptr) bool { return isatty.IsTerminal(fd) || isatty.IsCygwinTerminal(fd) }

var flags struct {
	target string
	config string
	plain  bool
}

// ui describes how to talk to the user for this run.
var ui struct {
	styled      bool // stdout is a terminal and --plain is off
	interactive bool // styled and stdin is a terminal: TUIs and prompts allowed
	stdinTTY    bool
}

var rootCmd = &cobra.Command{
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
		outTTY := isTerminal(os.Stdout.Fd())
		ui.stdinTTY = isTerminal(os.Stdin.Fd())
		ui.styled = outTTY && !flags.plain && os.Getenv("TERM") != "dumb"
		ui.interactive = ui.styled && ui.stdinTTY
		term.Setup(!ui.styled)
		if !outTTY {
			term.Width = 0
		}
	},
}

func init() {
	pf := rootCmd.PersistentFlags()
	pf.StringVarP(&flags.target, "target", "t", "", "target name from the config (default: the default or only target)")
	pf.StringVarP(&flags.config, "config", "c", "", "config file (default: .hoist/config.toml or .vscode/sftp.json, searched upward)")
	pf.BoolVar(&flags.plain, "plain", false, "plain output without colors or TUI")
	rootCmd.SetFlagErrorFunc(func(_ *cobra.Command, err error) error { return usageErr(err) })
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
	err := rootCmd.Execute()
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
