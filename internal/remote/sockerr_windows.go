package remote

import (
	"errors"
	"syscall"

	"golang.org/x/sys/windows"
)

// Winsock returns its own codes; the syscall.E* values on Windows are made up by Go.
var winsock = map[syscall.Errno]syscall.Errno{
	syscall.ECONNREFUSED:  windows.WSAECONNREFUSED,
	syscall.ECONNRESET:    windows.WSAECONNRESET,
	syscall.ECONNABORTED:  windows.WSAECONNABORTED,
	syscall.ETIMEDOUT:     windows.WSAETIMEDOUT,
	syscall.EADDRNOTAVAIL: windows.WSAEADDRNOTAVAIL,
	syscall.EADDRINUSE:    windows.WSAEADDRINUSE,
	syscall.ENETUNREACH:   windows.WSAENETUNREACH,
	syscall.EHOSTUNREACH:  windows.WSAEHOSTUNREACH,
	syscall.ENETDOWN:      windows.WSAENETDOWN,
	syscall.ENETRESET:     windows.WSAENETRESET,
}

// IsSockErr reports whether err is the socket error e, as POSIX or Winsock code.
func IsSockErr(err error, e syscall.Errno) bool {
	if errors.Is(err, e) {
		return true
	}
	w, ok := winsock[e]
	return ok && errors.Is(err, w)
}
