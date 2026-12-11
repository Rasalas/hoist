package remote

import (
	"net"
	"os"
	"syscall"
	"testing"
)

func TestWinsockCodesAreRecognized(t *testing.T) {
	t.Parallel()
	for e, w := range winsock {
		err := &net.OpError{Op: "read", Net: "tcp", Err: os.NewSyscallError("wsarecv", w)}
		if !IsSockErr(err, e) || !Transient(os.NewSyscallError("wsarecv", w)) {
			t.Errorf("%d not recognized as %v", w, e)
		}
	}
	if !IsConnLost(os.NewSyscallError("wsarecv", winsock[syscall.ECONNRESET])) {
		t.Error("a reset connection does not count as lost")
	}
}

// A real refused dial, so the code comes from Winsock itself.
func TestRefusedDialIsRecognized(t *testing.T) {
	t.Parallel()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	l.Close()
	c, err := net.Dial("tcp", addr)
	if err == nil {
		c.Close()
		t.Skip("another process took the port")
	}
	if !IsSockErr(err, syscall.ECONNREFUSED) {
		t.Errorf("not refused: %v", err)
	}
}
