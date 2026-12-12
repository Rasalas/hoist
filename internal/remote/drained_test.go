package remote

import (
	"bytes"
	"io"
	"net"
	"testing"
	"time"
)

// The server sent something the client never read, as session tickets are.
func TestDrainedConnCloseDeliversEverything(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	type result struct {
		n   int64
		err error
	}
	got, sent := make(chan result, 1), make(chan struct{})
	go func() {
		c, err := ln.Accept()
		if err != nil {
			got <- result{err: err}
			return
		}
		defer c.Close()
		_, err = c.Write(make([]byte, 500))
		close(sent)
		if err != nil {
			got <- result{err: err}
			return
		}
		time.Sleep(50 * time.Millisecond) // a reset now would drop what is still unread
		n, err := io.Copy(io.Discard, c)
		got <- result{n, err}
	}()
	raw, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	<-sent
	time.Sleep(20 * time.Millisecond)
	c := &drainedConn{raw}
	body := bytes.Repeat([]byte("x"), 32<<10)
	if _, err := c.Write(body); err != nil {
		t.Fatal(err)
	}
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
	if r := <-got; r.err != nil || r.n != int64(len(body)) {
		t.Errorf("the server read %d of %d bytes: %v", r.n, len(body), r.err)
	}
}

func TestDrainedConnCloseIsBounded(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		if c, err := ln.Accept(); err == nil {
			defer c.Close()
			_, _ = io.Copy(c, endless{}) // a download the client gives up
		}
	}()
	raw, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() { _ = (&drainedConn{raw}).Close(); close(done) }()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("Close kept reading")
	}
}

type endless struct{}

func (endless) Read(p []byte) (int, error) { return len(p), nil }
