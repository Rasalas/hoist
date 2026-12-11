//go:build windows

package proctree

import (
	"os/exec"
	"sync"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Tree is a started command and every process it starts, held in a job
// object; closing the job, or hoist's exit, kills them all.
type Tree struct {
	cmd  *exec.Cmd
	job  windows.Handle
	once sync.Once
}

// Start starts cmd suspended, puts it into a new kill-on-close job and lets
// it run, so not even its first child escapes the job. group is for Unix.
func Start(cmd *exec.Cmd, _ bool) (*Tree, error) {
	job, err := newJob()
	if err != nil {
		return nil, err
	}
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.CreationFlags |= windows.CREATE_SUSPENDED
	if err := cmd.Start(); err != nil {
		windows.CloseHandle(job)
		return nil, err
	}
	t := &Tree{cmd: cmd, job: job}
	pid := uint32(cmd.Process.Pid)
	if err := assign(job, pid); err != nil {
		// Without the job the command still runs; Kill then ends only it.
		windows.CloseHandle(job)
		t.job = 0
	}
	resume(pid)
	return t, nil
}

func newJob() (windows.Handle, error) {
	job, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return 0, err
	}
	info := windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION{
		BasicLimitInformation: windows.JOBOBJECT_BASIC_LIMIT_INFORMATION{LimitFlags: windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE},
	}
	if _, err := windows.SetInformationJobObject(job, windows.JobObjectExtendedLimitInformation,
		uintptr(unsafe.Pointer(&info)), uint32(unsafe.Sizeof(info))); err != nil {
		windows.CloseHandle(job)
		return 0, err
	}
	return job, nil
}

func assign(job windows.Handle, pid uint32) error {
	h, err := windows.OpenProcess(windows.PROCESS_SET_QUOTA|windows.PROCESS_TERMINATE, false, pid)
	if err != nil {
		return err
	}
	defer windows.CloseHandle(h)
	return windows.AssignProcessToJobObject(job, h)
}

// resume starts the threads of a process created suspended.
func resume(pid uint32) {
	snap, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPTHREAD, 0)
	if err != nil {
		return
	}
	defer windows.CloseHandle(snap)
	te := windows.ThreadEntry32{Size: uint32(unsafe.Sizeof(windows.ThreadEntry32{}))}
	for err := windows.Thread32First(snap, &te); err == nil; err = windows.Thread32Next(snap, &te) {
		if te.OwnerProcessID != pid {
			continue
		}
		if th, err := windows.OpenThread(windows.THREAD_SUSPEND_RESUME, false, te.ThreadID); err == nil {
			_, _ = windows.ResumeThread(th)
			windows.CloseHandle(th)
		}
	}
}

// Terminate ends the tree; Windows has no polite signal for it.
func (t *Tree) Terminate() { t.Kill() }

// Kill ends every process of the tree.
func (t *Tree) Kill() {
	if t.job == 0 {
		_ = t.cmd.Process.Kill()
		return
	}
	t.Close()
}

// Close closes the job, which kills what is still running in it.
func (t *Tree) Close() {
	t.once.Do(func() {
		if t.job != 0 {
			windows.CloseHandle(t.job)
		}
	})
}
