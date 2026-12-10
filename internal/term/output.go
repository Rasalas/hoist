// Package term writes line-oriented output through the shared theme.
package term

import (
	"fmt"
	"io"
	"os"

	"github.com/rasalas/hoist/internal/ui/theme"
	xterm "golang.org/x/term"
)

// W receives normal output, E warnings and errors. Tests swap them.
var (
	W io.Writer = os.Stdout
	E io.Writer = os.Stderr
)

// T is the active theme. Setup replaces it once flags are parsed.
var T = theme.New(theme.Options{Plain: true})

// Width is the terminal width for cards and lists; 0 means unlimited
// (output to a file or pipe).
var Width int

// Setup selects plain (no escape codes, ASCII glyphs) or styled output.
func Setup(plain bool) {
	T = theme.New(theme.Options{Plain: plain})
	Width = 0
	if w, _, err := xterm.GetSize(int(os.Stdout.Fd())); err == nil && w > 0 {
		Width = w
	}
}

// Height is the terminal height, or 0 when unknown.
func Height() int {
	if _, h, err := xterm.GetSize(int(os.Stdout.Fd())); err == nil {
		return h
	}
	return 0
}

// Pass prints a success line.
func Pass(msg string) {
	fmt.Fprintf(W, "%s %s\n", T.Styles.OK.Render(T.Glyphs.OK), msg)
}

// Fail prints a failure line to E.
func Fail(msg string) {
	fmt.Fprintf(E, "%s %s\n", T.Styles.Fail.Render(T.Glyphs.Fail), msg)
}

// Warn prints a warning to E.
func Warn(msg string) {
	fmt.Fprintf(E, "%s %s\n", T.Styles.Warn.Render("warning:"), msg)
}

// Info prints a muted informational line.
func Info(msg string) {
	fmt.Fprintf(W, "%s\n", T.Styles.Muted.Render(msg))
}
