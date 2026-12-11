package task

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"os/exec"
	"slices"
	"time"

	"github.com/rasalas/hoist/internal/proctree"
)

// LocalCommand is a command run on this machine.
type LocalCommand struct {
	Command string // run with sh -c (see proctree.Shell)
	Dir     string
	Env     []string // the whole environment, KEY=value
	Out     io.Writer
}

// RunLocalFunc runs a local command; tests inject one through app.Runtime.
type RunLocalFunc func(ctx context.Context, c LocalCommand) (int, error)

// RunLocal runs c with sh -c. When ctx ends, the command and everything it
// started are ended: SIGTERM to its process group, SIGKILL 5 seconds later;
// on Windows its job object is closed.
func RunLocal(ctx context.Context, c LocalCommand) (int, error) {
	sh, err := proctree.Shell()
	if err != nil {
		return -1, err
	}
	cmd := exec.Command(sh, "-c", c.Command)
	cmd.Dir, cmd.Env, cmd.Stdout, cmd.Stderr = c.Dir, c.Env, c.Out, c.Out
	// A process that left the group may hold the output open; stop waiting for it.
	cmd.WaitDelay = 5 * time.Second
	tree, err := proctree.Start(cmd, true)
	if err != nil {
		return -1, err
	}
	defer tree.Close()
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case err = <-done:
	case <-ctx.Done():
		tree.Terminate()
		// Repeat it: a child caught between fork and exec can miss the first one.
		tick := time.NewTicker(250 * time.Millisecond)
		defer tick.Stop()
		kill := time.After(5 * time.Second)
		for {
			select {
			case <-done:
				return -1, ctx.Err()
			case <-tick.C:
				tree.Terminate()
			case <-kill:
				tree.Kill()
				<-done
				return -1, ctx.Err()
			}
		}
	}
	var ee *exec.ExitError
	switch {
	case errors.As(err, &ee):
		return ee.ExitCode(), nil
	case errors.Is(err, exec.ErrWaitDelay): // the command succeeded; a straggler kept its output
		return 0, nil
	case err != nil:
		return -1, err
	}
	return 0, nil
}

// LocalExecutor runs build tasks on this machine.
type LocalExecutor struct {
	Run     RunLocalFunc // nil means RunLocal
	BaseEnv []string     // the environment the task's variables are added to
}

func (e LocalExecutor) Supports(s Spec) error {
	if !s.Local {
		return fmt.Errorf("task %s runs on the server", s.Name)
	}
	return nil
}

func (e LocalExecutor) Exec(ctx context.Context, s Spec, dir string, out io.Writer) (int, error) {
	run := e.Run
	if run == nil {
		run = RunLocal
	}
	env := slices.Clone(e.BaseEnv)
	for _, k := range slices.Sorted(maps.Keys(s.Env)) {
		env = append(env, k+"="+s.Env[k])
	}
	return run(ctx, LocalCommand{Command: s.Command, Dir: dir, Env: env, Out: out})
}
