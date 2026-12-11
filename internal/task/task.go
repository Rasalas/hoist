// Package task runs the commands of a release target's hooks: the build on
// this machine, before_switch, after_switch and after_rollback on the
// server (ADR 037). Output is redacted before anyone sees it.
package task

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"time"

	"github.com/rasalas/hoist/internal/config"
)

// Spec is one task of one hook, resolved against a target.
type Spec struct {
	Name    string `json:"name"`
	Hook    string `json:"hook"`
	Builtin bool   `json:"builtin,omitempty"`
	// Command is the shell command; empty for tasks hoist runs itself (doctor)
	// and for tasks the PHP agent runs (PHP, Artisan) on targets without a shell.
	Command string `json:"command,omitempty"`
	// PHP is a project file returning callable(array $ctx): int; Artisan an
	// artisan command line. Only targets without a shell set them (ADR 052).
	PHP         string        `json:"php,omitempty"`
	Artisan     string        `json:"artisan,omitempty"`
	Local       bool          `json:"local,omitempty"`
	Timeout     time.Duration `json:"timeout"`
	OnFailure   string        `json:"on_failure"`
	Destructive bool          `json:"destructive,omitempty"`
	// EnvNames lists the variables the task gets; their values stay in Env,
	// which is never serialized.
	EnvNames []string          `json:"env,omitempty"`
	Env      map[string]string `json:"-"`
}

// Agent reports whether the PHP agent runs the task.
func (s Spec) Agent() bool { return s.PHP != "" || s.Artisan != "" }

// Warns reports whether a failure only warns.
func (s Spec) Warns() bool { return s.OnFailure == config.OnFailureWarn }

// Status is what a task came to.
type Status string

const (
	Done    Status = "done"
	Failed  Status = "failed"
	Warned  Status = "warned" // failed with on_failure = "warn"
	Skipped Status = "skipped"
)

// TailLines is how many output lines a Result keeps.
const TailLines = 40

// Result is how a task ended. Tail and Error are redacted.
type Result struct {
	Name     string   `json:"name"`
	Hook     string   `json:"hook"`
	Status   Status   `json:"status"`
	ExitCode int      `json:"exit_code"`
	TookMS   int64    `json:"took_ms"`
	Error    string   `json:"error,omitempty"`
	Tail     []string `json:"tail,omitempty"`
	// Destructive marks a task that may have changed the database.
	Destructive bool `json:"destructive,omitempty"`
}

// Took is the duration the task ran.
func (r Result) Took() time.Duration { return time.Duration(r.TookMS) * time.Millisecond }

// Event reports a task's progress: a start (Line and Result empty), an
// output line, or the end (Result set).
type Event struct {
	Index, Total int
	Spec         Spec
	Line         string
	End          *Result
}

// Executor runs commands somewhere: on this machine or on the server.
type Executor interface {
	// Supports reports why the executor cannot run spec, or nil.
	Supports(Spec) error
	// Exec runs spec in dir, writing stdout and stderr to out (not yet
	// redacted). A command that ran and failed returns its exit code and a nil error.
	Exec(ctx context.Context, spec Spec, dir string, out io.Writer) (int, error)
}

// ErrTimeout is the error of a task that ran past its timeout.
var ErrTimeout = errors.New("timed out")

// Runner runs the tasks of one hook in order, redacting their output.
type Runner struct {
	Executor Executor
	Dir      string
	Redactor *Redactor
	// Log receives every redacted line, prefixed per task; nil drops it.
	Log io.Writer
	On  func(Event)
	// Internal runs tasks without a command (doctor); nil fails them.
	Internal func(ctx context.Context, s Spec, line func(string)) error
}

// RunAll runs specs until one fails with on_failure fail; the rest are
// Skipped. failed reports that stop.
func (r *Runner) RunAll(ctx context.Context, specs []Spec) (results []Result, failed bool) {
	for i, s := range specs {
		if failed || ctx.Err() != nil {
			results = append(results, Result{Name: s.Name, Hook: s.Hook, Status: Skipped, Destructive: s.Destructive})
			continue
		}
		res := r.Run(ctx, s, i, len(specs))
		results = append(results, res)
		failed = res.Status == Failed
	}
	return results, failed
}

// Run runs one task.
func (r *Runner) Run(ctx context.Context, s Spec, i, n int) Result {
	on := r.On
	if on == nil {
		on = func(Event) {}
	}
	on(Event{Index: i, Total: n, Spec: s})
	if r.Log != nil {
		fmt.Fprintf(r.Log, "==> %s (%s)\n", s.Name, s.Hook)
	}
	lw := &lineWriter{red: r.Redactor, emit: func(l string) {
		if r.Log != nil {
			fmt.Fprintln(r.Log, "    "+l)
		}
		on(Event{Index: i, Total: n, Spec: s, Line: l})
	}}
	start := time.Now()
	tctx, cancel := context.WithTimeout(ctx, s.Timeout)
	defer cancel()
	code, err := 0, error(nil)
	switch {
	case s.Command == "" && !s.Agent() && r.Internal != nil:
		err = r.Internal(tctx, s, func(l string) { lw.Write([]byte(l + "\n")) })
		if err != nil {
			code = 1
		}
	case s.Command == "" && !s.Agent():
		err = fmt.Errorf("task %s has no command", s.Name)
	default:
		if err = r.Executor.Supports(s); err == nil {
			code, err = r.Executor.Exec(tctx, s, r.Dir, lw)
		}
	}
	lw.flush()
	if tctx.Err() == context.DeadlineExceeded && ctx.Err() == nil {
		err = fmt.Errorf("%w after %s", ErrTimeout, s.Timeout)
	}
	res := Result{Name: s.Name, Hook: s.Hook, Status: Done, ExitCode: code, TookMS: time.Since(start).Milliseconds(), Tail: lw.tail, Destructive: s.Destructive}
	switch {
	case err != nil:
		res.Status, res.Error = Failed, r.Redactor.Redact(err.Error())
		if res.ExitCode == 0 {
			res.ExitCode = -1
		}
	case code != 0:
		res.Status, res.Error = Failed, fmt.Sprintf("exit status %d", code)
	}
	if res.Status == Failed && s.Warns() {
		res.Status = Warned
	}
	if r.Log != nil {
		fmt.Fprintf(r.Log, "<== %s %s in %s\n", s.Name, res.Status, res.Took().Round(time.Millisecond))
	}
	on(Event{Index: i, Total: n, Spec: s, End: &res})
	return res
}

// lineWriter splits output into redacted lines and keeps the last TailLines.
type lineWriter struct {
	mu   sync.Mutex
	red  *Redactor
	emit func(string)
	buf  []byte
	tail []string
}

// maxLine bounds a line without a newline (progress bars).
const maxLine = 4096

func (w *lineWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.buf = append(w.buf, p...)
	for {
		i := bytes.IndexAny(w.buf, "\r\n")
		if i < 0 {
			if len(w.buf) > maxLine {
				w.line(string(w.buf[:maxLine]))
				w.buf = w.buf[maxLine:]
				continue
			}
			return len(p), nil
		}
		w.line(string(w.buf[:i]))
		w.buf = w.buf[i+1:]
	}
}

func (w *lineWriter) flush() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if len(w.buf) > 0 {
		w.line(string(w.buf))
		w.buf = nil
	}
}

func (w *lineWriter) line(l string) {
	l = strings.TrimRight(w.red.Redact(l), " \t")
	if l == "" {
		return
	}
	w.tail = append(w.tail, l)
	if len(w.tail) > TailLines {
		w.tail = w.tail[len(w.tail)-TailLines:]
	}
	w.emit(l)
}
