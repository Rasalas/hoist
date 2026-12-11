package app

import (
	"context"
	"errors"
	"fmt"
)

// Exit codes (AGENTS.md). cmd turns them into the process exit status.
const (
	ExitOK           = 0
	ExitFailure      = 1   // transfer, connection or auth errors; the server is unchanged or fully restored
	ExitUsage        = 2   // config, git range or missing confirmation
	ExitDrift        = 3   // server files differ from what hoist expected (push/rollback stopped, verify mismatch)
	ExitInconsistent = 4   // a late failure could not be undone; the server holds a mix of old and new files
	ExitAbort        = 130 // user aborted
)

// ExitError carries the exit code of a failed use case. Err is nil when
// the use case already reported what went wrong.
type ExitError struct {
	Code int
	Err  error
}

func (e *ExitError) Error() string {
	if e.Err == nil {
		return fmt.Sprintf("exit %d", e.Code)
	}
	return e.Err.Error()
}

func (e *ExitError) Unwrap() error { return e.Err }

// Usage, Failure and Silent build ExitErrors.
func Usage(err error) error             { return &ExitError{Code: ExitUsage, Err: err} }
func Usagef(f string, a ...any) error   { return Usage(fmt.Errorf(f, a...)) }
func Failure(err error) error           { return &ExitError{Code: ExitFailure, Err: err} }
func Silent(code int) error             { return &ExitError{Code: code} }
func failuref(f string, a ...any) error { return Failure(fmt.Errorf(f, a...)) }

// ErrCancelled means a person cancelled at a prompt (esc, ctrl+c): exit 130.
var ErrCancelled = errors.New("cancelled")

// Cancelled marks err, an interrupted prompt, as ErrCancelled and keeps its message.
func Cancelled(err error) error { return cancelled{err} }

type cancelled struct{ err error }

func (c cancelled) Error() string   { return c.err.Error() }
func (c cancelled) Unwrap() []error { return []error{c.err, ErrCancelled} }

// ExitCode maps an error of a use case to its exit code.
func ExitCode(err error) int {
	var ee *ExitError
	switch {
	case err == nil:
		return ExitOK
	case Aborted(err):
		return ExitAbort
	case errors.As(err, &ee):
		return ee.Code
	}
	return ExitFailure
}

// Aborted reports whether a person cancelled before anything changed: at a
// prompt, or with ctrl+c or a hangup that ended the run's context (exit 130).
func Aborted(err error) bool {
	if errors.Is(err, ErrCancelled) {
		return true
	}
	if !errors.Is(err, context.Canceled) {
		return false
	}
	var ee *ExitError
	return !errors.As(err, &ee) || ee.Code == ExitFailure
}
