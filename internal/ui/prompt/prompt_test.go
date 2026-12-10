package prompt

import (
	"bytes"
	"errors"
	"strings"
	"syscall"
	"testing"
	"testing/iotest"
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
