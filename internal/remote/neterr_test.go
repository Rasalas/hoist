package remote

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/textproto"
	"os"
	"syscall"
	"testing"
	"time"
)

func TestTransientClassification(t *testing.T) {
	t.Parallel()
	readErr := func(e error) error { return &net.OpError{Op: "read", Net: "tcp", Err: os.NewSyscallError("read", e)} }
	retried := []error{
		readErr(syscall.EADDRNOTAVAIL),
		readErr(syscall.ECONNRESET),
		&net.OpError{Op: "dial", Net: "tcp", Err: os.NewSyscallError("connect", syscall.ECONNREFUSED)},
		fmt.Errorf("list x: %w", os.ErrDeadlineExceeded),
		&textproto.Error{Code: 421, Msg: "Timeout"},
		&textproto.Error{Code: 425, Msg: "Unable to build data connection"},
		&textproto.Error{Code: 426, Msg: "Connection closed; transfer aborted"},
		io.ErrUnexpectedEOF,
		errors.New("read tcp 192.0.2.1:52814->198.51.100.7:30004: read: can't assign requested address"),
	}
	for _, err := range retried {
		if !Transient(err) {
			t.Errorf("not transient: %v", err)
		}
	}
	kept := []error{
		nil,
		&AuthError{Err: &textproto.Error{Code: 530, Msg: "Login incorrect"}},
		&fs.PathError{Op: "stat", Path: "x", Err: fs.ErrNotExist},
		&textproto.Error{Code: 550, Msg: "Permission denied"},
		&textproto.Error{Code: 452, Msg: "Insufficient storage"},
		&tls.CertificateVerificationError{Err: errors.New("x509: certificate signed by unknown authority")},
		context.Canceled,
		&HostKeyChangedError{Host: "deploy.example.invalid"},
	}
	for _, err := range kept {
		if Transient(err) {
			t.Errorf("transient: %v", err)
		}
	}
}

// script answers List and Download from a list of errors, then succeeds.
// Sessions made with again share the list and the count.
type script struct {
	remotetestless
	errs    []error
	calls   int
	partial bool // a failing Download writes a byte first
	shared  *script
}

func (s *script) again() *script { return &script{shared: s} }

func (s *script) next() error {
	if s.shared != nil {
		return s.shared.next()
	}
	s.calls++
	if len(s.errs) == 0 {
		return nil
	}
	err := s.errs[0]
	s.errs = s.errs[1:]
	return err
}

func (s *script) List(context.Context, string) ([]Entry, error) {
	if err := s.next(); err != nil {
		return nil, err
	}
	return []Entry{{Name: "ok"}}, nil
}

func (s *script) Download(_ context.Context, _ string, w io.Writer, _ int64) error {
	err := s.next()
	if err != nil && s.partial {
		_, _ = w.Write([]byte("x"))
		return err
	}
	if err != nil {
		return err
	}
	_, _ = w.Write([]byte("whole"))
	return nil
}

func TestReconnectingRetriesTransientReadsThreeTimes(t *testing.T) {
	t.Parallel()
	reset := &textproto.Error{Code: 426, Msg: "Connection closed; transfer aborted"}
	lost := &net.OpError{Op: "read", Net: "tcp", Err: os.NewSyscallError("read", syscall.EADDRNOTAVAIL)}
	cases := []struct {
		name      string
		errs      []error
		dials     int
		calls     int
		ok        bool
		attempts  int
		permanent bool
	}{
		{"a data connection that failed once", []error{reset}, 0, 2, true, 0, false},
		{"a lost session is redialled", []error{lost, lost}, 2, 3, true, 0, false},
		{"gives up after four attempts", []error{reset, reset, reset, reset}, 0, 4, false, 4, false},
		{"permanent errors are not retried", []error{&textproto.Error{Code: 550, Msg: "No such file"}}, 0, 1, false, 0, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			first := &script{errs: tc.errs}
			dials := 0
			c := quick(Reconnecting(first, DialFunc(func(context.Context) (Client, error) {
				dials++
				return first.again(), nil
			})))
			_, err := c.List(context.Background(), "www")
			if (err == nil) != tc.ok || dials != tc.dials {
				t.Fatalf("err %v after %d dials", err, dials)
			}
			if first.calls != tc.calls {
				t.Errorf("%d calls, want %d", first.calls, tc.calls)
			}
			var ne *NetError
			if tc.attempts > 0 && (!errors.As(err, &ne) || ne.Attempts != tc.attempts || ne.Op != "list" || ne.Path != "www") {
				t.Errorf("err %#v, want a NetError after %d attempts", err, tc.attempts)
			}
			if tc.permanent && errors.As(err, &ne) {
				t.Errorf("a permanent error became %v", err)
			}
		})
	}
}

func TestReconnectingDownloadStartsOverOnlyWhenTheWriterCan(t *testing.T) {
	t.Parallel()
	cut := &textproto.Error{Code: 426, Msg: "Connection closed; transfer aborted"}
	s := &script{errs: []error{cut}, partial: true}
	c := quick(Reconnecting(s, nil))
	h := sha256.New()
	if err := c.Download(context.Background(), "a.php", h, 0); err != nil {
		t.Fatal(err)
	}
	if want := sha256.Sum256([]byte("whole")); string(h.Sum(nil)) != string(want[:]) {
		t.Error("the hash kept the bytes of the cut attempt")
	}
	s = &script{errs: []error{cut}, partial: true}
	c = quick(Reconnecting(s, nil))
	if err := c.Download(context.Background(), "a.php", io.MultiWriter(io.Discard), 0); err == nil || s.calls != 1 {
		t.Errorf("a writer that cannot start over was retried: err %v, %d calls", err, s.calls)
	}
}

func TestReconnectingBackoffEndsOnCancel(t *testing.T) {
	t.Parallel()
	s := &script{errs: []error{&textproto.Error{Code: 425, Msg: "Can't open data connection"}}}
	c := Reconnecting(s, nil)
	SetRetryDelays(c, []time.Duration{time.Hour})
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(20*time.Millisecond, cancel)
	start := time.Now()
	_, err := c.List(ctx, "www")
	if !errors.Is(err, context.Canceled) || time.Since(start) > 5*time.Second {
		t.Errorf("err %v after %s", err, time.Since(start))
	}
	if s.calls != 1 {
		t.Errorf("%d calls after the cancel", s.calls)
	}
}

func TestReconnectingWritesAreNotRetried(t *testing.T) {
	t.Parallel()
	f := &failingWrites{err: &net.OpError{Op: "write", Net: "tcp", Err: os.NewSyscallError("write", syscall.EPIPE)}}
	c := quick(Reconnecting(f, DialFunc(func(context.Context) (Client, error) { t.Error("a write redialled"); return f, nil })))
	err := c.Rename(context.Background(), "a.tmp", "a")
	var ne *NetError
	if !errors.As(err, &ne) || ne.Op != "rename" || ne.Attempts != 1 || f.calls != 1 {
		t.Errorf("err %v, %d calls", err, f.calls)
	}
}

type failingWrites struct {
	remotetestless
	err   error
	calls int
}

func (f *failingWrites) Rename(context.Context, string, string) error { f.calls++; return f.err }
