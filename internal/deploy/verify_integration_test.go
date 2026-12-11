//go:build integration

package deploy

import (
	"context"
	"fmt"
	"io"
	"net"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/rasalas/hoist/internal/remote"
	"github.com/rasalas/hoist/internal/remote/testservers"
)

// Verify over one and over four connections finds the same, and the
// timings show what the extra connections buy (go test -v; more files with
// HOIST_VERIFY_FILES).
func TestVerifyWholeTreeOverSeveralConnections(t *testing.T) {
	n, rtt := 30, 20*time.Millisecond
	if v, err := strconv.Atoi(os.Getenv("HOIST_VERIFY_FILES")); err == nil && v > 0 {
		n = v
	}
	testservers.Each(t, func(t *testing.T, s testservers.Server) {
		ctx := context.Background()
		root := testservers.Root(t)
		c := s.Dial(t, root)
		var wants []Want
		for i := range n {
			rel := fmt.Sprintf("wp-content/d%02d/f%03d.php", i%12, i)
			body := strings.Repeat(fmt.Sprintf("<?php // coupon %d\n", i), 100)
			p := remote.Join(root, rel)
			if err := c.MkdirAll(ctx, filepathDir(p)); err != nil {
				t.Fatal(err)
			}
			if err := c.Upload(ctx, strings.NewReader(body), p); err != nil {
				t.Fatal(err)
			}
			if i%10 == 3 {
				body = strings.Replace(body, "coupon", "invoice", 1)[:len(body)] // same size, other content
			}
			wants = append(wants, Want{Rel: rel, Remote: p, Size: int64(len(body)), Content: func() ([]byte, error) { return []byte(body), nil }})
		}
		// Every byte from the server arrives rtt late, like on a real network.
		opts := s.Options(t, root)
		opts.NetDial = func(ctx context.Context, network, addr string) (net.Conn, error) {
			conn, err := (&net.Dialer{}).DialContext(ctx, network, addr)
			if err != nil {
				return nil, err
			}
			time.Sleep(rtt)
			return delayed(conn, rtt), nil
		}
		dial := func(ctx context.Context) (remote.Client, error) {
			cl, err := remote.Dial(ctx, opts)
			if err != nil {
				return nil, err
			}
			rc := remote.Reconnecting(cl, remote.DialFunc(func(ctx context.Context) (remote.Client, error) { return remote.Dial(ctx, opts) }))
			remote.SetRetryDelays(rc, []time.Duration{100 * time.Millisecond, 300 * time.Millisecond, time.Second})
			return rc, nil
		}
		main, err := dial(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer main.Close()
		var took [2]time.Duration
		for k, jobs := range []int{1, 4} {
			start := time.Now()
			checks, err := Verify(ctx, main, wants, VerifyOptions{Jobs: jobs, Dial: dial})
			took[k] = time.Since(start)
			if err != nil {
				t.Fatalf("jobs %d: %v", jobs, err)
			}
			bad := 0
			for i, ch := range checks {
				if ch.Status != VerifyOK {
					bad++
					if i%10 != 3 || ch.Status != VerifyDiffers {
						t.Errorf("jobs %d: %+v", jobs, ch)
					}
				}
			}
			if bad != n/10 {
				t.Errorf("jobs %d: %d differ, want %d", jobs, bad, n/10)
			}
		}
		t.Logf("%s: %d files, rtt %s, 1 connection %s, 4 connections %s (%.1fx)", s.Name, n, rtt, took[0].Round(time.Millisecond), took[1].Round(time.Millisecond), float64(took[0])/float64(took[1]))
	})
}

// delayedConn hands out what the server sent only after a fixed delay;
// throughput stays as it is.
type delayedConn struct {
	net.Conn
	chunks chan chunk
	rest   []byte
	err    error
}

type chunk struct {
	data []byte
	at   time.Time
	err  error
}

func delayed(c net.Conn, d time.Duration) net.Conn {
	dc := &delayedConn{Conn: c, chunks: make(chan chunk, 1024)}
	go func() {
		for {
			buf := make([]byte, 32<<10)
			n, err := c.Read(buf)
			dc.chunks <- chunk{data: buf[:n], at: time.Now().Add(d), err: err}
			if err != nil {
				close(dc.chunks)
				return
			}
		}
	}()
	return dc
}

func (c *delayedConn) Read(p []byte) (int, error) {
	for len(c.rest) == 0 {
		if c.err != nil {
			return 0, c.err
		}
		ch, ok := <-c.chunks
		if !ok {
			return 0, io.EOF
		}
		time.Sleep(time.Until(ch.at))
		c.rest, c.err = ch.data, ch.err
	}
	n := copy(p, c.rest)
	c.rest = c.rest[n:]
	return n, nil
}
