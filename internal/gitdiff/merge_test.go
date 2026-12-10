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
