// Package term writes line-oriented output through the shared theme.
package term

import (
	"fmt"
	"io"
	"os"

	"github.com/rasalas/hoist/internal/ui/theme"
)

// W receives normal output, E warnings and errors. Tests swap them.
var (
	W io.Writer = os.Stdout
	E io.Writer = os.Stderr
)

// T is the active theme. Setup replaces it once flags are parsed.
var T = theme.New(theme.Options{Plain: true})

// Setup selects plain (no escape codes, ASCII glyphs) or styled output.
func Setup(plain bool) { T = theme.New(theme.Options{Plain: plain}) }

// Header prints a section header.
func Header(title string) {
	fmt.Fprintf(W, "%s\n", T.Styles.SectionHeader.Render(title))
}

// Pass prints a success line.
func Pass(msg string) {
	fmt.Fprintf(W, "%s %s\n", T.Styles.TextSuccess.Render(T.Glyphs.OK), msg)
}

// Fail prints a failure line to E.
func Fail(msg string) {
	fmt.Fprintf(E, "%s %s\n", T.Styles.TextDanger.Render(T.Glyphs.Fail), msg)
}

// Warn prints a warning to E.
func Warn(msg string) {
	fmt.Fprintf(E, "%s %s\n", T.Styles.TextWarning.Render("warning:"), msg)
}

// Info prints a muted informational line.
func Info(msg string) {
	fmt.Fprintf(W, "%s\n", T.Styles.TextMuted.Render(msg))
}
