// Package app holds hoist's use cases without Cobra, Lip Gloss or package
// state (ADR 026). What a run needs from its process comes in a Runtime.
package app

import (
	"context"
	"io"
	"time"

	"github.com/rasalas/hoist/internal/remote"
)

// Runtime is what one run of hoist gets from its process. Tests build one
// with buffers, a fake terminal and an in-memory dialer.
type Runtime struct {
	Stdout, Stderr io.Writer
	Dir            string // working directory: config search and relative paths
	Getenv         func(string) string
	StdinTTY       bool
	StdoutTTY      bool
	Dial           func(context.Context, remote.Options) (remote.Client, error)
	Now            func() time.Time
	// Line and YesNo ask on the terminal.
	Line  func(question string) (string, error)
	YesNo func(question string, def bool) (bool, error)
}
