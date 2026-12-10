package task

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"os/exec"
	"slices"
	"syscall"
	"time"
)

// LocalCommand is a command run on this machine.
type LocalCommand struct {
	Command string // run with sh -c
	Dir     string
	Env     []string // the whole environment, KEY=value
	Out     io.Writer
}

// RunLocalFunc runs a local command; tests inject one through app.Runtime.
type RunLocalFunc func(ctx context.Context, c LocalCommand) (int, error)

// RunLocal runs c with sh -c in its own process group, which ctx's end kills.
func RunLocal(ctx context.Context, c LocalCommand) (int, error) {
	cmd := exec.Command("sh", "-c", c.Command)
	cmd.Dir, cmd.Env, cmd.Stdout, cmd.Stderr = c.Dir, c.Env, c.Out, c.Out
	setpgid(cmd)
	if err := cmd.Start(); err != nil {
		return -1, err
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	var err error
	select {
	case err = <-done:
	case <-ctx.Done():
		kill(cmd, syscall.SIGTERM)
		select {
		case err = <-done:
		case <-time.After(5 * time.Second):
			kill(cmd, syscall.SIGKILL)
			err = <-done
		}
		return -1, ctx.Err()
	}
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return ee.ExitCode(), nil
	}
	if err != nil {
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
