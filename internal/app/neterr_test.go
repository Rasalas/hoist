package app

import (
	"errors"
	"net"
	"net/textproto"
	"os"
	"strings"
	"syscall"
	"testing"

	"github.com/rasalas/hoist/internal/remote"
)

func TestExplainNetworkFailures(t *testing.T) {
	t.Parallel()
	addr := &net.OpError{Op: "read", Net: "tcp", Err: os.NewSyscallError("read", syscall.EADDRNOTAVAIL)}
	cases := []struct {
		err   error
		title string
		has   []string
	}{
		{Failure(&remote.NetError{Op: "download", Path: "www/wp-content/themes/acme/style.css", Attempts: 4, Err: addr}),
			"The connection to the server failed while downloading www/wp-content/themes/acme/style.css (tried 4 times)",
			[]string{"can't assign requested address", "VPN", "Nothing on the server was changed."}},
		{&remote.NetError{Op: "list", Path: "www/invoices", Attempts: 4, Err: &textproto.Error{Code: 425, Msg: "Unable to build data connection"}},
			"The connection to the server failed while listing www/invoices (tried 4 times)",
			[]string{"passive", "--jobs", "Nothing on the server was changed."}},
		{&remote.NetError{Op: "upload", Path: "www/a.php", Attempts: 1, Err: sockErr(syscall.ECONNRESET)},
			"The connection to the server failed while uploading www/a.php", []string{"closed"}},
		{&connectError{host: "ftp.acme-shop.invalid", err: &net.OpError{Op: "dial", Net: "tcp", Err: os.NewSyscallError("connect", syscall.ECONNREFUSED)}},
			"The connection to the server failed while connecting to ftp.acme-shop.invalid", []string{"refused the connection", "host and port"}},
	}
	for _, c := range cases {
		text, lines := Explain(c.err)
		all := strings.Join(lines, "\n")
		if text != c.title {
			t.Errorf("title %q, want %q", text, c.title)
		}
		for _, h := range c.has {
			if !strings.Contains(all, h) {
				t.Errorf("%q: lines lack %q:\n%s", c.title, h, all)
			}
		}
		if strings.Contains(c.title, "uploading") && strings.Contains(all, "Nothing on the server") {
			t.Errorf("a failed write claims nothing changed")
		}
	}
	if text, lines := Explain(Failure(errors.New("550 permission denied"))); text != "550 permission denied" || lines != nil {
		t.Errorf("other errors pass through: %q %q", text, lines)
	}
}

func sockErr(e syscall.Errno) error {
	return &net.OpError{Op: "read", Net: "tcp", Err: os.NewSyscallError("read", e)}
}
