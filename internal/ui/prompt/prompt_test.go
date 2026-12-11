package prompt

import (
	"bytes"
	"errors"
	"io"
	"strings"
	"syscall"
	"testing"
	"testing/iotest"
	"time"
)

func TestReadLine(t *testing.T) {
	cases := []struct {
		in, want string
		err      error
	}{
		{"host\r", "host", nil},
		{"hosx\x7ft\r", "host", nil},
		{"abc\x15ok\r", "ok", nil},
		{"a\x1b[Ab\r", "ab", nil},
		{"äb\x7f\x7fc\r", "c", nil},
		{"typed\x03", "", ErrInterrupted},
		{"\x04", "", ErrInterrupted},
		{"", "", ErrInterrupted},
	}
	for _, c := range cases {
		var out bytes.Buffer
		got, err := ReadLine(strings.NewReader(c.in), &out, true)
		if got != c.want || !errors.Is(err, c.err) && err != c.err {
			t.Errorf("ReadLine(%q) = %q, %v; want %q, %v", c.in, got, err, c.want, c.err)
		}
	}
}

func TestReadLineWithoutEcho(t *testing.T) {
	var out bytes.Buffer
	got, err := ReadLine(strings.NewReader(" s3cret \r"), &out, false)
	if err != nil || got != " s3cret " {
		t.Fatalf("got %q, %v (passwords keep their spaces)", got, err)
	}
	if strings.Contains(out.String(), "s3cret") {
		t.Errorf("password echoed: %q", out.String())
	}
}

// A terminal that goes away (EIO) ends a question like ctrl+c.
func TestReadLineEndsOnAReadError(t *testing.T) {
	var out bytes.Buffer
	_, err := ReadLine(iotest.ErrReader(syscall.EIO), &out, true)
	if !errors.Is(err, ErrInterrupted) || !errors.Is(err, syscall.EIO) {
		t.Fatalf("err = %v, want ErrInterrupted wrapping EIO", err)
	}
}

// A hangup ends a question even when the terminal read never returns.
func TestStoppableEndsABlockedRead(t *testing.T) {
	r, w := io.Pipe()
	defer w.Close()
	stop := make(chan struct{})
	s := &stoppable{r: r, stop: stop}
	go func() { _, _ = w.Write([]byte("ab")) }()
	line := make(chan error, 1)
	go func() {
		_, err := ReadLine(s, io.Discard, false)
		line <- err
	}()
	time.Sleep(20 * time.Millisecond)
	close(stop)
	select {
	case err := <-line:
		if !errors.Is(err, ErrInterrupted) || !errors.Is(err, errHangup) {
			t.Errorf("err %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the read outlived the hangup")
	}
}

func TestStoppablePassesInput(t *testing.T) {
	s := &stoppable{r: strings.NewReader("yes\r"), stop: make(chan struct{})}
	if got, err := ReadLine(s, io.Discard, true); got != "yes" || err != nil {
		t.Errorf("%q %v", got, err)
	}
}
