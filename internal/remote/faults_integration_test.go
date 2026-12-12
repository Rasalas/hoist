//go:build integration

package remote

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// faultNet dials the Docker servers and breaks chosen connections on the
// client side. FTP passive mode tells the client which port to dial, so a
// dial to any port but the control port is a data connection.
type faultNet struct {
	t       *testing.T
	control string // the port of the control (or SSH) connection

	mu       sync.Mutex
	fail     []error // errors for the next data connection dials
	cutAfter int64   // the next data (or, with cutControl, control) connection breaks after this many bytes
	cutCtl   bool
	data     int        // data connections dialled
	ctl      []net.Conn // control connections, newest last
}

func (f *faultNet) dial(ctx context.Context, network, addr string) (net.Conn, error) {
	_, port, _ := net.SplitHostPort(addr)
	isData := port != f.control
	f.mu.Lock()
	defer f.mu.Unlock()
	if isData {
		f.data++
		if len(f.fail) > 0 {
			err := f.fail[0]
			f.fail = f.fail[1:]
			return nil, &net.OpError{Op: "dial", Net: network, Err: os.NewSyscallError("connect", err)}
		}
	}
	c, err := (&net.Dialer{Timeout: 5 * time.Second}).DialContext(ctx, network, addr)
	if err != nil {
		return nil, err
	}
	if f.cutAfter > 0 && isData != f.cutCtl {
		c, f.cutAfter = &cutConn{Conn: c, left: f.cutAfter}, 0
	}
	if !isData {
		f.ctl = append(f.ctl, c)
	}
	return c, nil
}

// arm makes the next data connection (or control connection) break after n bytes.
func (f *faultNet) arm(n int64, control bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.cutAfter, f.cutCtl = n, control
}

// drop resets the newest control connection, as a router that forgot it would.
func (f *faultNet) drop() {
	f.mu.Lock()
	defer f.mu.Unlock()
	if tc, ok := f.ctl[len(f.ctl)-1].(*net.TCPConn); ok {
		_ = tc.SetLinger(0)
	}
	_ = f.ctl[len(f.ctl)-1].Close()
}

// cutConn reads left bytes, then fails like a reset connection.
type cutConn struct {
	net.Conn
	mu   sync.Mutex
	left int64
}

func (c *cutConn) Read(p []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.left <= 0 {
		_ = c.Conn.Close()
		return 0, &net.OpError{Op: "read", Net: "tcp", Err: os.NewSyscallError("read", syscall.ECONNRESET)}
	}
	if int64(len(p)) > c.left {
		p = p[:c.left]
	}
	n, err := c.Conn.Read(p)
	c.left -= int64(n)
	return n, err
}

type faultServer struct {
	name  string
	proto string
	port  int
}

var faultServers = []faultServer{{"ftp", FTP, 2122}, {"ftps", FTP, 2121}, {"proftpd", FTP, 2123}, {"vsftpd", FTP, 2124}, {"sftp", SFTP, 2222}}

// faultClient dials s through a faultNet, wrapped in Reconnecting with short
// waits; dials counts the redials.
func faultClient(t *testing.T, s faultServer) (Client, *faultNet, *int) {
	t.Helper()
	fn := &faultNet{t: t, control: strconv.Itoa(s.port)}
	pw, _ := password("hoistpw")
	o := Options{Endpoint: target(s.proto, s.port), Password: pw, Warn: func(string) {}, NetDial: fn.dial}
	if s.proto == SFTP {
		o.HostKeys = trustAll(t)
	}
	c, err := Dial(ctx, o)
	if err != nil {
		t.Fatal(err)
	}
	dials := 0
	rc := Reconnecting(c, DialFunc(func(ctx context.Context) (Client, error) { dials++; return Dial(ctx, o) }))
	SetRetryDelays(rc, []time.Duration{50 * time.Millisecond, 100 * time.Millisecond, 200 * time.Millisecond})
	t.Cleanup(func() { rc.Close() })
	return rc, fn, &dials
}

// faultFixture uploads a file big enough to be cut mid-transfer.
func faultFixture(t *testing.T, c Client) (dir, file string, sum [32]byte) {
	t.Helper()
	dir = fmt.Sprintf("www/faults-%d", time.Now().UnixNano())
	file = dir + "/invoices.php"
	body := bytes.Repeat([]byte("<?php // invoice 2026-0042\n"), 8000) // ~200 KB
	if err := c.MkdirAll(ctx, dir); err != nil {
		t.Fatal(err)
	}
	if err := c.Upload(ctx, bytes.NewReader(body), file); err != nil {
		t.Fatal(err)
	}
	return dir, file, sha256.Sum256(body)
}

func downloadSum(t *testing.T, c Client, p string) ([32]byte, error) {
	t.Helper()
	h := sha256.New()
	err := c.Download(ctx, p, h, 0)
	var s [32]byte
	copy(s[:], h.Sum(nil))
	return s, err
}

func TestFaultDataConnectionRefusedOnce(t *testing.T) {
	for _, s := range faultServers[:4] {
		t.Run(s.name, func(t *testing.T) {
			c, fn, dials := faultClient(t, s)
			dir, file, want := faultFixture(t, c)
			for _, errno := range []syscall.Errno{syscall.ECONNREFUSED, syscall.EADDRNOTAVAIL} {
				fn.mu.Lock()
				fn.fail = []error{errno}
				fn.mu.Unlock()
				if got, err := downloadSum(t, c, file); err != nil || got != want {
					t.Fatalf("download after %v: %v", errno, err)
				}
			}
			fn.mu.Lock()
			fn.fail = []error{syscall.ECONNREFUSED}
			fn.mu.Unlock()
			if es, err := c.List(ctx, dir); err != nil || len(es) != 1 {
				t.Fatalf("list after a refused data connection: %v %v", es, err)
			}
			if *dials != 0 {
				t.Errorf("redialled %d times; the control connection was fine", *dials)
			}
		})
	}
}

func TestFaultDataConnectionCutMidTransfer(t *testing.T) {
	for _, s := range faultServers {
		t.Run(s.name, func(t *testing.T) {
			c, fn, dials := faultClient(t, s)
			_, file, want := faultFixture(t, c)
			// SFTP has no data connections: the SSH connection itself breaks.
			fn.arm(64<<10, s.proto == SFTP)
			if s.proto == SFTP {
				if err := c.Close(); err != nil { // the next call redials through the cutting dialer
					t.Fatal(err)
				}
			}
			fn.mu.Lock()
			before := fn.data
			fn.mu.Unlock()
			got, err := downloadSum(t, c, file)
			if err != nil || got != want {
				t.Fatalf("download cut after 64 KiB: %v (sum ok %v)", err, got == want)
			}
			fn.mu.Lock()
			armed, data := fn.cutAfter, fn.data-before
			fn.mu.Unlock()
			if armed != 0 {
				t.Fatal("the cut was never armed on a connection")
			}
			if s.proto == SFTP && *dials < 2 {
				t.Errorf("%d redials; the cut session should have been replaced", *dials)
			}
			if s.proto != SFTP && data != 2 {
				t.Errorf("%d data connections, want the cut one and the retry", data)
			}
		})
	}
}

func TestFaultControlConnectionDroppedBetweenFiles(t *testing.T) {
	for _, s := range faultServers {
		t.Run(s.name, func(t *testing.T) {
			c, fn, dials := faultClient(t, s)
			dir, file, want := faultFixture(t, c)
			if _, err := downloadSum(t, c, file); err != nil {
				t.Fatal(err)
			}
			fn.drop()
			if got, err := downloadSum(t, c, file); err != nil || got != want {
				t.Fatalf("download after the connection dropped: %v", err)
			}
			if _, err := c.Stat(ctx, dir+"/invoices.php"); err != nil {
				t.Fatalf("stat after the redial: %v", err)
			}
			if *dials != 1 {
				t.Errorf("redials = %d, want 1", *dials)
			}
		})
	}
}

func TestFaultPermanentErrorsAreNotRetried(t *testing.T) {
	for _, s := range faultServers {
		t.Run(s.name, func(t *testing.T) {
			c, fn, dials := faultClient(t, s)
			dir, _, _ := faultFixture(t, c)
			fn.mu.Lock()
			before := fn.data
			fn.mu.Unlock()
			err := c.Download(ctx, dir+"/missing.php", &bytes.Buffer{}, 0)
			var ne *NetError
			if err == nil || errors.As(err, &ne) || Transient(err) {
				t.Fatalf("missing file: %v", err)
			}
			if !errors.Is(err, fs.ErrNotExist) && !strings.Contains(err.Error(), "550") && !strings.Contains(strings.ToLower(err.Error()), "not exist") {
				t.Errorf("missing file: %v", err)
			}
			fn.mu.Lock()
			after := fn.data
			fn.mu.Unlock()
			if *dials != 0 || after-before > 1 {
				t.Errorf("retried a missing file: %d redials, %d data connections", *dials, after-before)
			}
		})
	}
}

// Closing the data connection with unread session tickets reset it on Linux,
// and vsftpd refused most uploads of this size.
func TestUploadsOverTLSArriveWhole(t *testing.T) {
	for _, s := range faultServers[1:4] {
		t.Run(s.name, func(t *testing.T) {
			c, _, _ := faultClient(t, s)
			body := bytes.Repeat([]byte("invoice line 0123456789\n"), 12<<10)
			for i := range 10 {
				p := fmt.Sprintf("www/whole-%d.txt", i)
				if err := c.Upload(ctx, bytes.NewReader(body), p); err != nil {
					t.Fatal(err)
				}
				if e, err := c.Stat(ctx, p); err != nil || e.Size != int64(len(body)) {
					t.Fatalf("%s has %d of %d bytes: %v", p, e.Size, len(body), err)
				}
				if err := c.Remove(ctx, p); err != nil {
					t.Fatal(err)
				}
			}
		})
	}
}
