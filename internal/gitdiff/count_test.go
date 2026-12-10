package gitdiff

import (
	"strings"
	"testing"
)

func TestCount(t *testing.T) {
	cases := []struct {
		a, b     string
		add, del int
	}{
		{"", "a\nb\n", 2, 0},
		{"a\nb\n", "", 0, 2},
		{"a\nb\nc\n", "a\nB\nc\n", 1, 1},
		{"a\nb\nc\n", "a\nc\n", 0, 1},
		{"a\nc\n", "a\nb\nc\nd\n", 2, 0},
		{"x", "x\n", 1, 1}, // a missing final newline changes the line, like git
		{"same\n", "same\n", 0, 0},
		{"a\nb\nc\nd\n", "d\nc\nb\na\n", 3, 3},
	}
	for _, c := range cases {
		add, del, ok := Count([]byte(c.a), []byte(c.b))
		if !ok || add != c.add || del != c.del {
			t.Errorf("Count(%q, %q) = +%d -%d %v, want +%d -%d", c.a, c.b, add, del, ok, c.add, c.del)
		}
	}
	if _, _, ok := Count([]byte("PNG\x00"), []byte("x")); ok {
		t.Error("binary content must not be counted")
	}
}

func TestCountLargeRewriteStaysFast(t *testing.T) {
	var a, b strings.Builder
	for i := 0; i < 60000; i++ {
		a.WriteString("old line\n")
		b.WriteString("new line\n")
	}
	add, del, ok := Count([]byte(a.String()), []byte(b.String()))
	if !ok || add != 60000 || del != 60000 {
		t.Errorf("+%d -%d", add, del)
	}
}
