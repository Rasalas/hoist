//go:build !(darwin || freebsd || netbsd || openbsd || dragonfly || linux)

package tui

func quiet(int) func() { return func() {} }

func flush(int) {}
