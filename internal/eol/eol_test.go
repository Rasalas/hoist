package eol

import (
	"bytes"
	"math/rand"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSame(t *testing.T) {
	text := "<?php\necho 'Äpfel';\n"
	for _, c := range []struct {
		name, a, b string
		want       bool
	}{
		{"identical", text, text, true},
		{"both empty", "", "", true},
		{"LF to CRLF", "a\nb\n", "a\r\nb\r\n", true},
		{"CRLF to LF", "a\r\nb\r\n", "a\nb\n", true},
		{"mixed and LF", "a\r\nb\nc\n", "a\nb\nc\n", true},
		{"mixed and CRLF", "a\r\nb\nc\n", "a\r\nb\r\nc\r\n", true},
		{"mixed two ways, same size", "a\r\nb\n", "a\nb\r\n", true},
		{"no final newline on both", "a\nb", "a\r\nb", true},
		{"Latin-1 text", "caf\xe9\n", "caf\xe9\r\n", true},
		{"blank lines", "\n\n\n", "\r\n\r\n\r\n", true},
		{"the same lone CR on both", "a\rb\nc\n", "a\rb\r\nc\r\n", true},
		{"a missing final newline", "a\nb\n", "a\r\nb", false},
		{"a CR at the very end", "a\nb", "a\nb\r", false},
		{"lone CR for LF", "a\nb\n", "a\rb\r", false},
		{"a doubled CR", "a\r\nb\r\n", "a\r\r\nb\r\r\n", false},
		{"a real edit", "a\nb\n", "a\r\nB\r\n", false},
		{"an added line of the right size", "a\nb\nc\n", "a\nb\nc\nd\n", false},
		{"trailing space", "a\n", "a \n", false},
		{"BOM", "a\n", "\xef\xbb\xbfa\r\n", false},
		{"empty and one line", "", "\n", false},
		{"binary with a NUL", "PNG\x00\n\n", "PNG\x00\r\n\r\n", false},
		{"identical binary", "PNG\x00\n", "PNG\x00\n", true},
		{"a NUL after a long text head", strings.Repeat("text\n", 4000) + "\x00", strings.Repeat("text\r\n", 4000) + "\x00", false},
		{"compressed data without a NUL", "x\x9c\x03\x04\x1f\n\x8b\x01\n", "x\x9c\x03\x04\x1f\r\n\x8b\x01\r\n", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := Same([]byte(c.a), []byte(c.b)); got != c.want {
				t.Errorf("Same(a, b) = %v", got)
			}
			if got := Same([]byte(c.b), []byte(c.a)); got != c.want {
				t.Errorf("Same(b, a) = %v", got)
			}
		})
	}
}

func TestStyle(t *testing.T) {
	for s, want := range map[string]string{"": "", "a": "", "a\r": "", "a\n": LF, "a\r\n": CRLF, "a\r\nb\n": Mixed, "a\x00\n": ""} {
		if got := Of([]byte(s)).Style(); got != want {
			t.Errorf("Style(%q) = %q, want %q", s, got, want)
		}
	}
}

func TestFits(t *testing.T) {
	for _, c := range []struct {
		s    string
		from int64 // sizes that fit; from > to: none
		to   int64
	}{
		{"a\nb\n", 5, 6},
		{"a\r\nb\r\n", 4, 5},
		{"a\r\nb\n", 4, 6}, // its own size too: the other line may have the CRLF
		{"ab", 1, 0},
		{"", 1, 0},
		{"a\x00\nb\n", 1, 0},
	} {
		d := Of([]byte(c.s))
		for size := int64(0); size < 12; size++ {
			if got, want := d.Fits(size), size >= c.from && size <= c.to; got != want {
				t.Errorf("Of(%q).Fits(%d) = %v", c.s, size, got)
			}
		}
	}
}

// Any split of the stream gives the digest of the whole, and changed line
// endings are always recognized and always fit by size.
func TestRandomLineEndings(t *testing.T) {
	rnd := rand.New(rand.NewSource(1))
	for i := 0; i < 3000; i++ {
		var a, b bytes.Buffer
		for n := rnd.Intn(12); n > 0; n-- {
			switch rnd.Intn(5) {
			case 0:
				a.WriteByte('\r')
				b.WriteByte('\r')
				// A LF right after a lone CR would make it a CRLF.
				a.WriteByte('x')
				b.WriteByte('x')
			case 1, 2:
				a.WriteByte('y')
				b.WriteByte('y')
			default:
				ends := []string{"\n", "\r\n"}
				a.WriteString(ends[rnd.Intn(2)])
				b.WriteString(ends[rnd.Intn(2)])
			}
		}
		da, db := Of(a.Bytes()), Of(b.Bytes())
		if !da.Same(db) || !Same(a.Bytes(), b.Bytes()) {
			t.Fatalf("%q and %q are not the same", a.Bytes(), b.Bytes())
		}
		if !bytes.Equal(a.Bytes(), b.Bytes()) && !da.Fits(db.Size) {
			t.Fatalf("%q does not fit the size of %q", a.Bytes(), b.Bytes())
		}
		if !bytes.Equal(ToLF(a.Bytes()), ToLF(b.Bytes())) {
			t.Fatalf("ToLF differs for %q and %q", a.Bytes(), b.Bytes())
		}
		h := NewHasher()
		for rest := a.Bytes(); len(rest) > 0; {
			n := 1 + rnd.Intn(len(rest))
			h.Write(rest[:n])
			rest = rest[n:]
		}
		if h.Digest() != da {
			t.Fatalf("digest of %q depends on how it is written", a.Bytes())
		}
	}
}

func TestHasherReset(t *testing.T) {
	h := NewHasher()
	h.Write([]byte("cut off\r"))
	h.Reset()
	h.Write([]byte("a\nb\n"))
	if h.Digest() != Of([]byte("a\nb\n")) {
		t.Error("a reset hasher remembers what was written before")
	}
}

func TestOfFile(t *testing.T) {
	p := filepath.Join(t.TempDir(), "a.php")
	if err := os.WriteFile(p, []byte("a\r\nb\r\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	d, err := OfFile(p)
	if err != nil || !d.Same(Of([]byte("a\nb\n"))) || d.Style() != CRLF {
		t.Errorf("OfFile = %+v, %v", d, err)
	}
}

func TestFromLF(t *testing.T) {
	// A CR before a CRLF is content, not part of the line ending.
	for _, s := range []string{"", "a", "a\r\nb\r\n", "a\r\r\nb"} {
		if got := FromLF(ToLF([]byte(s))); string(got) != s {
			t.Errorf("round trip of %q gives %q", s, got)
		}
	}
}
