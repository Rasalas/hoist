//go:build !windows

package remote

import (
	"errors"
	"syscall"
)

// IsSockErr reports whether err is the socket error e.
func IsSockErr(err error, e syscall.Errno) bool { return errors.Is(err, e) }
