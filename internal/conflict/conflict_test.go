package conflict

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const block = "<<<<<<< local\nmine\n=======\ntheirs\n>>>>>>> server\n"

var cases = []struct {
	name, text string
	want       int
}{
	{"a block", "<?php\n\n" + block, 3},
	{"the first line", block, 1},
	{"the first of two", "a\n" + block + "b\n" + block, 2},
	{"diff3 style", "a\n<<<<<<< local\nmine\n||||||| deployed 1a2b3c4\nold\n=======\ntheirs\n>>>>>>> server\n", 2},
	{"CRLF", strings.ReplaceAll("a\n"+block, "\n", "\r\n"), 2},
	{"no line ending at the end", "a\n" + strings.TrimSuffix(block, "\n"), 2},
	{"empty sides", "<<<<<<< local\n=======\n>>>>>>> server\n", 1},
	{"a heading in the server's side", "<<<<<<< local\nmine\n=======\nTitle\n=======\n>>>>>>> server\n", 1},
	{"an orphan before the block", "<<<<<<< local\nmine\n" + block, 3},
	{"after long lines", strings.Repeat("x", 100_000) + "\n" + block, 2},

	{"empty", "", 0},
	{"a Markdown heading", "Coupons\n=======\n\nText\n", 0},
	{"headings and quotes", "Coupons\n=======\n\n>>>>>>> a quote in a quote\n", 0},
	{"no end", "<<<<<<< local\nmine\n=======\ntheirs\n", 0},
	{"no middle", "<<<<<<< local\nmine\n>>>>>>> server\n", 0},
	{"no start", "mine\n=======\ntheirs\n>>>>>>> server\n", 0},
	{"the wrong order", ">>>>>>> server\n=======\n<<<<<<< local\n", 0},
	{"indented, as in a guide", "    <<<<<<< local\n    mine\n    =======\n    theirs\n    >>>>>>> server\n", 0},
	{"longer lines of characters", "<<<<<<<< a\n========\n>>>>>>>> b\n", 0},
	{"no label", "<<<<<<<local\n=======\n>>>>>>>server\n", 0},
	{"a middle with text", "<<<<<<< local\n=======x\n>>>>>>> server\n", 0},
	{"binary", "\x00\n" + block, 0},
	{"binary after the block", block + "\x00", 0},
}

func TestLine(t *testing.T) {
	for _, c := range cases {
		if got := Line([]byte(c.text)); got != c.want {
			t.Errorf("%s: line %d, want %d", c.name, got, c.want)
		}
	}
}

func TestScannerTakesAnyChunks(t *testing.T) {
	for _, c := range cases {
		for _, size := range []int{1, 2, 3, 7, 8, 9, 64} {
			var s Scanner
			for b := []byte(c.text); len(b) > 0; {
				n := min(size, len(b))
				if w, err := s.Write(b[:n]); w != n || err != nil {
					t.Fatal(w, err)
				}
				b = b[n:]
			}
			if got := s.Line(); got != c.want {
				t.Errorf("%s in chunks of %d: line %d, want %d", c.name, size, got, c.want)
			}
		}
	}
}

func TestFile(t *testing.T) {
	p := filepath.Join(t.TempDir(), "f")
	for _, c := range append(cases, struct {
		name, text string
		want       int
	}{"far into a large file", strings.Repeat("line\n", 50_000) + block, 50_001}) {
		if err := os.WriteFile(p, []byte(c.text), 0o644); err != nil {
			t.Fatal(err)
		}
		if got, err := File(p); got != c.want || err != nil {
			t.Errorf("%s: line %d (%v), want %d", c.name, got, err, c.want)
		}
	}
	if _, err := File(filepath.Join(t.TempDir(), "missing")); err == nil {
		t.Error("a missing file is an error")
	}
}
