//go:build windows

package task

import (
	"os/exec"
	"syscall"
)

func setpgid(*exec.Cmd) {}

func kill(cmd *exec.Cmd, _ syscall.Signal) {
	if cmd.Process != nil {
		_ = cmd.Process.Kill()
	}
}
