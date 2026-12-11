//go:build !windows

package proctree

import (
	"os/exec"
	"syscall"
)

// Tree is a started command and, with its own group, what it starts.
type Tree struct {
	cmd   *exec.Cmd
	group bool
}

// Start starts cmd; group puts it into a process group of its own, which
// an interactive shell must not have.
func Start(cmd *exec.Cmd, group bool) (*Tree, error) {
	if group {
		if cmd.SysProcAttr == nil {
			cmd.SysProcAttr = &syscall.SysProcAttr{}
		}
		cmd.SysProcAttr.Setpgid = true
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	return &Tree{cmd: cmd, group: group}, nil
}

// Terminate asks the tree to end (SIGTERM).
func (t *Tree) Terminate() { t.signal(syscall.SIGTERM) }

// Kill ends the tree at once.
func (t *Tree) Kill() { t.signal(syscall.SIGKILL) }

// Close releases the tree after Wait; on Unix there is nothing to release.
func (t *Tree) Close() {}

func (t *Tree) signal(sig syscall.Signal) {
	if t.group {
		_ = syscall.Kill(-t.cmd.Process.Pid, sig)
		return
	}
	_ = t.cmd.Process.Signal(sig)
}
