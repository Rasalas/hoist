package task

import (
	"context"
	"fmt"
	"io"
)

// PHPAgent runs a php or artisan task through the temporary PHP agent on
// a server without a shell (ADR 052).
type PHPAgent interface {
	Run(ctx context.Context, s Spec, out io.Writer) (int, error)
}

// PHPExecutor runs php and artisan tasks through the agent; nothing else
// runs on a server without a shell.
type PHPExecutor struct{ Agent PHPAgent }

func (e PHPExecutor) Supports(s Spec) error {
	switch {
	case s.Local:
		return fmt.Errorf("task %s runs on this machine", s.Name)
	case !s.Agent():
		return fmt.Errorf("task %s runs a shell command, and the server has no shell", s.Name)
	}
	return nil
}

func (e PHPExecutor) Exec(ctx context.Context, s Spec, _ string, out io.Writer) (int, error) {
	return e.Agent.Run(ctx, s, out)
}
