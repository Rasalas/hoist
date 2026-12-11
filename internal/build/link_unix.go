//go:build !windows

package build

func noSymlinks(error) bool { return false }
