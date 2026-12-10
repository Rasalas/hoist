//go:build darwin || freebsd || netbsd || openbsd || dragonfly || linux

package tui

import "golang.org/x/sys/unix"

// quiet stops the terminal from echoing keys and buffering lines while
// ctrl+c still raises SIGINT. It returns a function that undoes it.
func quiet(fd int) func() {
	old, err := unix.IoctlGetTermios(fd, ioctlGet)
	if err != nil {
		return func() {}
	}
	t := *old
	t.Lflag &^= unix.ECHO | unix.ICANON
	t.Cc[unix.VMIN], t.Cc[unix.VTIME] = 1, 0
	if unix.IoctlSetTermios(fd, ioctlSet, &t) != nil {
		return func() {}
	}
	return func() { _ = unix.IoctlSetTermios(fd, ioctlSet, old) }
}
