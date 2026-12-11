package app

import (
	"errors"
	"fmt"
	"net"
	"net/textproto"
	"os"
	"strings"
	"syscall"

	"github.com/rasalas/hoist/internal/remote"
)

// netProblem explains a network failure for people; the raw error stays in
// --json.
type netProblem struct {
	What  string // what hoist was doing: "downloading www/index.php"
	Tries int
	Cause string // the likely cause, in words
	Hint  string // what to check
	Read  bool   // a read-only call failed, so it changed nothing
}

const netHint = "Check the network connection, VPN and firewall, then run the command again."

// explainNet describes err when it is a network failure.
func explainNet(err error) (netProblem, bool) {
	var ne *remote.NetError
	isNet := errors.As(err, &ne)
	if !isNet && !remote.Transient(err) {
		return netProblem{}, false
	}
	p := netProblem{Hint: netHint}
	var ce *connectError
	if errors.As(err, &ce) && !isNet {
		p.What, p.Read = "connecting to "+ce.host, true
	}
	if isNet {
		p.Tries = ne.Attempts
		if r := ne.Reading(); r != "" {
			p.What, p.Read = r+" "+ne.Path, true
		} else {
			p.What = map[string]string{"upload": "uploading", "mkdir": "creating the folder", "remove": "deleting", "rename": "renaming",
				"rmdir": "removing the folder"}[ne.Op] + " " + ne.Path
		}
	}
	var te *textproto.Error
	var op *net.OpError
	var dns *net.DNSError
	switch {
	case remote.IsSockErr(err, syscall.EADDRNOTAVAIL) || contains(err, "assign requested address"):
		p.Cause = "this computer could not use its local network address (\"can't assign requested address\"); " +
			"this happens right after a network change, while a VPN connects or disconnects, or when the computer runs out of local ports"
	case errors.As(err, &te) && te.Code == 425:
		p.Cause = "the server could not open a data connection (FTP passive mode): too many transfers at once, or a firewall in the way"
		p.Hint = netHint + " FTP needs the server's passive data ports to be reachable; with many parallel connections, try fewer (--jobs)."
	case errors.As(err, &op) && op.Op == "dial" && isNet && remote.IsSockErr(err, syscall.ECONNREFUSED):
		p.Cause = "the server refused the data connection (FTP passive mode)"
		p.Hint = netHint + " FTP needs the server's passive data ports to be reachable; a firewall or VPN may block them."
	case remote.IsSockErr(err, syscall.ECONNREFUSED):
		p.Cause = "the server refused the connection"
		p.Hint = "Check host and port in the target, and whether a firewall or VPN blocks them."
	case errors.As(err, &dns):
		p.Cause = "the host name could not be resolved right now"
	case remote.IsSockErr(err, syscall.ENETUNREACH) || remote.IsSockErr(err, syscall.EHOSTUNREACH) || contains(err, "no route to host") || contains(err, "network is unreachable"):
		p.Cause = "the server is not reachable from this network"
	case errors.Is(err, os.ErrDeadlineExceeded) || isTimeout(err) || remote.IsSockErr(err, syscall.ETIMEDOUT):
		p.Cause = "the server stopped answering"
	case errors.As(err, &te) && te.Code == 421:
		p.Cause = "the server closed the session (" + te.Msg + ")"
	case errors.As(err, &te):
		p.Cause = fmt.Sprintf("the server broke off the transfer (%d %s)", te.Code, te.Msg)
	default:
		p.Cause = "the connection was closed, by the server or by something in between (a firewall, a VPN, a router)"
	}
	return p, true
}

func isTimeout(err error) bool {
	var ne net.Error
	return errors.As(err, &ne) && ne.Timeout()
}

func contains(err error, s string) bool {
	return err != nil && strings.Contains(strings.ToLower(err.Error()), s)
}

// connectError is a failed login or connection to host.
type connectError struct {
	host string
	err  error
}

func (e *connectError) Error() string { return "connect to " + e.host + ": " + e.err.Error() }
func (e *connectError) Unwrap() error { return e.err }

// Title is the first line: what failed and where.
func (p netProblem) Title() string {
	s := "The connection to the server failed"
	if p.What != "" {
		s += " while " + p.What
	}
	if p.Tries > 1 {
		s += fmt.Sprintf(" (tried %d times)", p.Tries)
	}
	return s
}

// Explain is what cmd prints for an error that ended a run: a network
// failure gets what failed, the likely cause and a hint; other errors their
// text.
func Explain(err error) (text string, lines []string) {
	p, ok := explainNet(err)
	if !ok {
		return err.Error(), nil
	}
	lines = []string{"  " + upper(p.Cause) + "."}
	if p.Read {
		lines = append(lines, "  Nothing on the server was changed.")
	}
	return p.Title(), append(lines, "  "+p.Hint)
}

func upper(s string) string {
	if s == "" || s[0] < 'a' || s[0] > 'z' {
		return s
	}
	return string(s[0]-'a'+'A') + s[1:]
}
