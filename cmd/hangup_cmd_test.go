package cmd

import (
	"bytes"
	"fmt"
	"os"
	"syscall"
	"testing"
	"time"

	"github.com/rasalas/hoist/internal/ui/prompt"
)

// runStatus is run with the exit status the process would end with.
func runStatus(t *testing.T, dir string, args ...string) (stdout, stderr string, code int) {
	t.Helper()
	var out, errb bytes.Buffer
	rt := *testRuntime(t)
	rt.Stdout, rt.Stderr, rt.Dir = &out, &errb, dir
	c, root := newCLI(&rt)
	root.SetArgs(args)
	err := root.Execute()
	var caught os.Signal
	if s := c.caught.Load(); s != nil {
		caught = *s
	}
	return out.String(), errb.String(), exitStatus(err, caught)
}

func TestWindowsConsoleCloseIsAHangup(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		goos      string
		sig, want os.Signal
	}{
		{"windows", syscall.SIGTERM, syscall.SIGHUP},
		{"windows", os.Interrupt, os.Interrupt},
		{"linux", syscall.SIGTERM, syscall.SIGTERM},
		{"darwin", syscall.SIGHUP, syscall.SIGHUP},
	} {
		if got := hangupOf(c.goos, c.sig); got != c.want {
			t.Errorf("%s %v: %v, want %v", c.goos, c.sig, got, c.want)
		}
	}
}

// A terminal that goes away without a hangup (a closed Windows console)
// ends the run like one: exit 129, nothing uploaded, the lock released.
func TestTerminalGoneEndsTheRunLikeAHangup(t *testing.T) {
	t.Parallel()
	dir := project(t, "staging")
	mem := fakeServer(t, editServer())
	tmp := editEnv(t, appendLine("x"))
	rt := testRuntime(t)
	gone := make(chan struct{})
	rt.TerminalGone = func(<-chan struct{}) <-chan struct{} { return gone }
	rt.Line = func(string) (string, error) {
		close(gone)
		// What the prompt does when the console goes away.
		return "", fmt.Errorf("%w: the terminal was closed", prompt.ErrInterrupted)
	}
	_, _, code := runStatus(t, dir, "--plain", "edit", ".htaccess")
	if code != 129 || mustGet(t, mem, "/www/.htaccess") != "Deny from all\n" || len(leftovers(t, tmp)) > 0 {
		t.Errorf("code %d", code)
	}
	if _, ok := mem.Get("/www/.hoist/lock.json"); ok {
		t.Error("the lock must be released")
	}
}

// A run that still hangs after a hangup (a console read that never returns)
// ends the process with 129 when the deadline passes.
func TestHangupDeadlineEndsAStuckRun(t *testing.T) {
	t.Parallel()
	dir := project(t, "staging")
	fakeServer(t, editServer())
	editEnv(t, appendLine("x"))
	rt := testRuntime(t)
	gone, release := make(chan struct{}), make(chan struct{})
	exited := make(chan int, 1)
	rt.TerminalGone = func(<-chan struct{}) <-chan struct{} { return gone }
	rt.HangupExit, rt.HangupDeadline = func(code int) { exited <- code }, 50*time.Millisecond
	rt.Line = func(string) (string, error) {
		close(gone)
		<-release
		return "", prompt.ErrInterrupted
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		runStatus(t, dir, "--plain", "edit", ".htaccess")
	}()
	select {
	case code := <-exited:
		if code != 129 {
			t.Errorf("exit %d", code)
		}
	case <-time.After(10 * time.Second):
		t.Error("no exit after the deadline")
	}
	close(release)
	<-done
}
