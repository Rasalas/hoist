package remote

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io/fs"
	"net"
	"net/textproto"
	"os"
	"strings"
	"syscall"

	"github.com/pkg/sftp"
)

// Transient reports whether err is a network failure that may be gone on
// the next attempt: a lost or reset connection, a timeout, a data
// connection that could not be opened (FTP passive mode), a local address
// that was not available, or an FTP 4xx reply about the connection.
// Login, permission, missing files and TLS verification are not.
func Transient(err error) bool {
	if err == nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	var ae *AuthError
	var hk *HostKeyChangedError
	var cv *tls.CertificateVerificationError
	var ua x509.UnknownAuthorityError
	var he x509.HostnameError
	var ci x509.CertificateInvalidError
	var alert tls.AlertError
	if errors.As(err, &ae) || errors.As(err, &hk) || errors.As(err, &cv) || errors.As(err, &ua) || errors.As(err, &he) ||
		errors.As(err, &ci) || errors.As(err, &alert) || errors.Is(err, fs.ErrNotExist) || errors.Is(err, fs.ErrPermission) {
		return false
	}
	var te *textproto.Error
	if errors.As(err, &te) {
		switch te.Code {
		case 421, 425, 426, 450, 451:
			return true
		}
		return false
	}
	var se *sftp.StatusError
	if errors.As(err, &se) {
		return false // the server answered: no such file, permission, failure
	}
	var dns *net.DNSError
	if errors.As(err, &dns) {
		return dns.IsTimeout || dns.IsTemporary
	}
	if IsConnLost(err) || errors.Is(err, os.ErrDeadlineExceeded) {
		return true
	}
	for _, e := range []syscall.Errno{syscall.ECONNREFUSED, syscall.ECONNABORTED, syscall.ETIMEDOUT, syscall.EADDRNOTAVAIL,
		syscall.EADDRINUSE, syscall.ENETUNREACH, syscall.EHOSTUNREACH, syscall.ENETDOWN, syscall.ENETRESET} {
		if errors.Is(err, e) {
			return true
		}
	}
	var ne net.Error
	if errors.As(err, &ne) && ne.Timeout() {
		return true
	}
	var op *net.OpError
	if errors.As(err, &op) {
		return true // any other socket error on the way to the server
	}
	m := strings.ToLower(err.Error())
	for _, s := range []string{"timeout", "timed out", "connection refused", "can't assign requested address", "cannot assign requested address",
		"network is unreachable", "no route to host", "connection aborted", "forcibly closed"} {
		if strings.Contains(m, s) {
			return true
		}
	}
	return false
}

// dataConn reports whether err happened on an FTP data connection while the
// control connection still answers: a reply code, or a failed dial (the
// control connection was dialled before).
func dataConn(err error) bool {
	var te *textproto.Error
	if errors.As(err, &te) {
		return te.Code != 421
	}
	var op *net.OpError
	return errors.As(err, &op) && op.Op == "dial"
}

// NetError is a network failure of one remote call, after Attempts tries.
type NetError struct {
	Op       string // list, stat, download, upload, mkdir, remove, rename, rmdir
	Path     string
	Attempts int
	Err      error
}

func (e *NetError) Error() string { return e.Op + " " + e.Path + ": " + e.Err.Error() }
func (e *NetError) Unwrap() error { return e.Err }

// Reading names what a read-only Op was doing ("downloading"); "" for writes.
func (e *NetError) Reading() string {
	switch e.Op {
	case "list":
		return "listing"
	case "stat":
		return "reading"
	case "download":
		return "downloading"
	}
	return ""
}
