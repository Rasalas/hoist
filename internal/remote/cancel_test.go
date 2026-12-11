package remote

import (
	"context"
	"errors"
	"io"
	"net"
	"strings"
	"testing"
	"time"
)

// silentServer accepts connections and never answers, like a firewall that
// lets the handshake through.
func silentServer(t *testing.T) Endpoint {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			t.Cleanup(func() { _ = c.Close() })
		}
	}()
	port := l.Addr().(*net.TCPAddr).Port
	return Endpoint{Protocol: FTP, Host: "127.0.0.1", Port: port, User: "u"}
}

func TestFTPDialEndsWithItsContext(t *testing.T) {
	t.Parallel()
	for _, proto := range []string{FTP, FTPS, FTPSImplicit} {
		e := silentServer(t)
		e.Protocol = proto
		ctx, cancel := context.WithCancel(context.Background())
		time.AfterFunc(100*time.Millisecond, cancel)
		start := time.Now()
		_, err := Dial(ctx, Options{Endpoint: e, Timeout: time.Minute})
		if !errors.Is(err, context.Canceled) || time.Since(start) > 5*time.Second {
			t.Errorf("%s: %v after %s", proto, err, time.Since(start))
		}
	}
}

func TestFTPDialGivesUpOnASilentServer(t *testing.T) {
	t.Parallel()
	_, err := Dial(context.Background(), Options{Endpoint: silentServer(t), Timeout: 200 * time.Millisecond})
	if err == nil || !strings.Contains(err.Error(), "no answer within 200ms") {
		t.Errorf("err = %v", err)
	}
}

func TestInterruptedKeepsTheCause(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	if err := Interrupted(ctx, io.EOF); err != io.EOF {
		t.Errorf("live context: %v", err)
	}
	cancel()
	err := Interrupted(ctx, io.EOF)
	if !errors.Is(err, context.Canceled) || !errors.Is(err, io.EOF) || err.Error() != "context canceled" {
		t.Errorf("ended context: %v", err)
	}
	if Interrupted(ctx, nil) != nil {
		t.Error("nil stays nil")
	}
}
