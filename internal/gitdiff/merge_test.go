package gitdiff

import (
	"strings"
	"testing"
)

func TestMergeFile(t *testing.T) {
	l := Labels{"local", "deployed abc1234", "server"}
	base := "a\nb\nc\nd\ne\n"
	got, n, err := MergeFile([]byte("A\nb\nc\nd\ne\n"), []byte(base), []byte("a\nb\nc\nd\nE\n"), l)
	if err != nil || n != 0 || string(got) != "A\nb\nc\nd\nE\n" {
		t.Errorf("clean merge %q %d %v", got, n, err)
	}
	got, n, err = MergeFile([]byte("a\nX\nc\nd\ne\n"), []byte(base), []byte("a\nY\nc\nd\ne\n"), l)
	if err != nil || n != 1 || !strings.Contains(string(got), "<<<<<<< local\nX\n=======\nY\n>>>>>>> server\n") {
		t.Errorf("conflict %q %d %v", got, n, err)
	}
	// Without a base only the differing region conflicts.
	got, n, err = MergeFile([]byte(base), nil, []byte("a\nb\nC\nd\ne\n"), Labels{"local", "no base", "server"})
	if err != nil || n != 1 || !strings.HasPrefix(string(got), "a\nb\n<<<<<<< local\nc\n=======\nC\n>>>>>>> server\nd\ne\n") {
		t.Errorf("no base %q %d %v", got, n, err)
	}
}

func TestUnmergeable(t *testing.T) {
	long := strings.Repeat("x", 1500)
	for in, want := range map[string]string{
		"plain\ntext\n":                       "",
		"a\x00b":                              "binary",
		long:                                  "minified",
		long + "\n":                           "minified",
		strings.Repeat("short line\n", 200):   "",
		"x" + strings.Repeat("y", 900) + "\n": "",
	} {
		if got := Unmergeable([]byte(in)); got != want {
			t.Errorf("%.20q: %q, want %q", in, got, want)
		}
	}
}

func TestMergeFileAcrossLineEndings(t *testing.T) {
	crlf := func(s string) string { return strings.ReplaceAll(s, "\n", "\r\n") }
	l := Labels{"local", "deployed abc1234", "server"}
	const (
		base   = "a\nb\nc\nd\ne\n"
		ours   = "A\nb\nc\nd\ne\n"
		theirs = "a\nb\nc\nd\nE\nf\n"
		both   = "A\nb\nc\nd\nE\nf\n"
	)
	for _, c := range []struct{ name, ours, base, theirs, want string }{
		{"server CRLF", ours, base, crlf(theirs), both},
		{"local CRLF", crlf(ours), base, theirs, crlf(both)},
		{"only the base LF", crlf(ours), base, crlf(theirs), crlf(both)},
		{"mixed local", "A\r\nb\nc\r\nd\ne\n", base, crlf(theirs), "A\r\nb\nc\r\nd\nE\nf\n"},
		{"mixed local, nothing changed on the server", "A\r\nb\nc\r\nd\ne", "a\nb\nc\nd\ne", crlf("a\nb\nc\nd\ne"), "A\r\nb\nc\r\nd\ne"},
		{"mixed local, lines removed and added", "a\r\nb\nc\r\nd\ne\r\n", base, "0\na\nd\ne\n", "0\r\na\r\nd\ne\r\n"},
		{"one local line without an ending", "a", "a", "a\r\nb\r\n", "a\r\nb\r\n"},
	} {
		got, n, err := MergeFile([]byte(c.ours), []byte(c.base), []byte(c.theirs), l)
		if err != nil || n != 0 || string(got) != c.want {
			t.Errorf("%s: %q %d %v, want %q", c.name, got, n, err, c.want)
		}
	}
	// A conflict covers the edited line only, and its markers fit the file.
	got, n, err := MergeFile([]byte(crlf("a\nX\nc\nd\ne\n")), []byte(base), []byte("a\nY\nc\nd\ne\n"), l)
	if want := crlf("a\n<<<<<<< local\nX\n=======\nY\n>>>>>>> server\nc\nd\ne\n"); err != nil || n != 1 || string(got) != want {
		t.Errorf("conflict %q %d %v", got, n, err)
	}
	// A lone CR is content, whatever the endings around it.
	got, n, err = MergeFile([]byte("a\rb\nc\nd\n"), []byte("a\rb\nc\nd\n"), []byte("a\rb\r\nc\r\nD\r\n"), l)
	if err != nil || n != 0 || string(got) != "a\rb\nc\nD\n" {
		t.Errorf("lone CR %q %d %v", got, n, err)
	}
}
