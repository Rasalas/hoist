// Package eol is hoist's one definition of "the same apart from line
// endings" (ADR 054): CRLF and LF count as equal, in either direction and
// line by line. Binary content never qualifies, and a lone CR, trailing
// spaces, a BOM or a missing final newline stay real differences.
package eol

import (
	"bytes"
	"crypto/sha256"
	"hash"
	"io"
	"os"
)

// Styles of a file's line endings (Digest.Style).
const (
	LF    = "LF"
	CRLF  = "CRLF"
	Mixed = "mixed"
)

// Digest is what comparing needs of one content, so a file can be compared
// while it streams in.
type Digest struct {
	Size int64
	Sum  [32]byte // sha256 of the content as it is
	// CRLF and LF count the line endings; both 0 for binary content.
	CRLF, LF int64

	text bool
	norm [32]byte // sha256 with every CRLF as LF
}

// Style names the line endings: LF, CRLF, Mixed, or "" without any.
func (d Digest) Style() string {
	switch {
	case !d.text || d.CRLF+d.LF == 0:
		return ""
	case d.CRLF == 0:
		return LF
	case d.LF == 0:
		return CRLF
	}
	return Mixed
}

// Text reports whether the content is text by git's rule for converting
// line endings: no NUL byte, and at most one other control character per
// 128 printable ones. A NUL alone would let through compressed data that happens to have none.
func (d Digest) Text() bool { return d.text }

// Same reports whether d and o are identical, or text that differs only in line endings.
func (d Digest) Same(o Digest) bool {
	return d.Size == o.Size && d.Sum == o.Sum || d.text && o.text && d.norm == o.norm
}

// Fits reports whether a different content of that size can be the same
// apart from line endings: each line ending is one or two bytes.
func (d Digest) Fits(size int64) bool {
	if !d.text || size == d.Size && d.Style() != Mixed {
		return false
	}
	least := d.Size - d.CRLF
	return size >= least && size <= least+d.CRLF+d.LF
}

// Hasher digests what is written to it. A download that starts over resets it.
type Hasher struct {
	raw, norm             hash.Hash
	size, crlf, lf        int64
	printable, unreadable int64
	cr, nul               bool // the last byte was a CR; a NUL was seen
	last                  byte
	buf                   []byte
}

// NewHasher starts an empty digest.
func NewHasher() *Hasher { return &Hasher{raw: sha256.New(), norm: sha256.New()} }

// Reset starts over.
func (h *Hasher) Reset() { *h = *NewHasher() }

func (h *Hasher) Write(p []byte) (int, error) {
	h.raw.Write(p)
	h.size += int64(len(p))
	if h.nul || len(p) == 0 {
		return len(p), nil
	}
	h.last = p[len(p)-1]
	out := h.buf[:0]
	for _, c := range p {
		if h.cr {
			h.cr = false
			if c == '\n' {
				h.crlf++
				out = append(out, '\n')
				continue
			}
			out = append(out, '\r')
		}
		switch {
		case c == '\r':
			h.cr = true
			continue
		case c == '\n':
			h.lf++
		case c == 0:
			h.nul = true
			return len(p), nil
		case c == '\b' || c == '\t' || c == '\f' || c == 0x1b || c >= ' ' && c != 0x7f:
			h.printable++
		default:
			h.unreadable++
		}
		out = append(out, c)
	}
	h.norm.Write(out)
	h.buf = out
	return len(p), nil
}

// Digest ends the content and returns its digest.
func (h *Hasher) Digest() Digest {
	d := Digest{Size: h.size}
	h.raw.Sum(d.Sum[:0])
	if h.last == 0x1a {
		h.unreadable-- // an old DOS end-of-file mark
	}
	if h.nul || h.printable>>7 < h.unreadable {
		return d
	}
	if h.cr {
		h.norm.Write([]byte{'\r'})
	}
	d.text, d.CRLF, d.LF = true, h.crlf, h.lf
	h.norm.Sum(d.norm[:0])
	return d
}

// Of digests b.
func Of(b []byte) Digest {
	h := NewHasher()
	_, _ = h.Write(b)
	return h.Digest()
}

// OfFile digests a local file.
func OfFile(p string) (Digest, error) {
	f, err := os.Open(p)
	if err != nil {
		return Digest{}, err
	}
	defer f.Close()
	h := NewHasher()
	if _, err := io.Copy(h, f); err != nil {
		return Digest{}, err
	}
	return h.Digest(), nil
}

// Same reports whether a and b are identical, or text that differs only in line endings.
func Same(a, b []byte) bool {
	if bytes.Equal(a, b) {
		return true
	}
	d := Of(a)
	return d.Fits(int64(len(b))) && d.Same(Of(b))
}

// Only reports whether a and b are text that differs in line endings and nothing else.
func Only(a, b []byte) bool { return !bytes.Equal(a, b) && Same(a, b) }

// ToLF returns text with every CRLF as LF. It returns b itself when nothing changes.
func ToLF(b []byte) []byte {
	if !bytes.Contains(b, []byte("\r\n")) {
		return b
	}
	return bytes.ReplaceAll(b, []byte("\r\n"), []byte("\n"))
}

// FromLF returns LF text with CRLF line endings.
func FromLF(b []byte) []byte { return bytes.ReplaceAll(b, []byte("\n"), []byte("\r\n")) }
