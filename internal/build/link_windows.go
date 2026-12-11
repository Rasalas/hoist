//go:build windows

package build

import (
	"errors"

	"golang.org/x/sys/windows"
)

// noSymlinks reports the error Windows gives without the symlink privilege
// (no administrator, no developer mode).
func noSymlinks(err error) bool { return errors.Is(err, windows.ERROR_PRIVILEGE_NOT_HELD) }
