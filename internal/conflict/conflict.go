// Package conflict is hoist's one definition of an unresolved merge (ADR
// 058): a text file with a complete block of git's conflict markers, each at
// the start of a line and in order: "<<<<<<< ", "=======", ">>>>>>> ".
package conflict

import (
	"bytes"
	"io"
	"os"
)

// binaryWindow is how far git looks for a NUL byte to call a file binary.
const binaryWindow = 8000

// Line returns the line number of the first conflict block in b, 0 without one.
func Line(b []byte) int {
	var s Scanner
	_, _ = s.Write(b)
	return s.Line()
}

// File is Line for a file on disk. It stops reading at the first block, or
// once the file proves binary.
func File(p string) (int, error) {
	f, err := os.Open(p)
	if err != nil {
		return 0, err
	}
	defer f.Close()
	var s Scanner
	buf := make([]byte, 64<<10)
	for !s.done() {
		n, err := f.Read(buf)
		_, _ = s.Write(buf[:n])
		if err == io.EOF {
			break
		}
		if err != nil {
			return 0, err
		}
	}
	return s.Line(), nil
}

// Scanner finds the first conflict block in content written to it, so that a
// file is searched while it is hashed. The zero value is ready to use.
type Scanner struct {
	size   int64
	binary bool
	lines  int  // finished lines
	in     bool // inside a line longer than head
	head   []byte
	open   int // line of the latest "<<<<<<< " without its end, 0 outside a block
	middle bool
	found  int
}

// done reports whether more content cannot change Line.
func (s *Scanner) done() bool { return s.binary || s.found > 0 && s.size >= binaryWindow }

// Line is the line number of the first block so far, 0 without one.
func (s *Scanner) Line() int {
	if s.binary {
		return 0
	}
	if s.found == 0 && len(s.head) > 0 {
		c := *s // a last line without a line ending
		c.marker(s.head)
		return c.found
	}
	return s.found
}

// markerSize is how many characters git repeats in a marker.
const markerSize = 7

func (s *Scanner) Write(p []byte) (int, error) {
	n := len(p)
	if s.size < binaryWindow && bytes.IndexByte(p[:min(int64(n), binaryWindow-s.size)], 0) >= 0 {
		s.binary = true
	}
	s.size += int64(n)
	if s.binary || s.found > 0 {
		return n, nil
	}
	for len(p) > 0 && s.found == 0 {
		i := bytes.IndexByte(p, '\n')
		line := p
		if i >= 0 {
			line = p[:i]
		}
		switch {
		case s.in: // only the start of a line matters
		case len(s.head) == 0 && i >= 0:
			s.marker(line)
		default:
			s.head = append(s.head, line[:min(len(line), markerSize+1-len(s.head))]...)
			s.in = len(s.head) > markerSize
			if s.in || i >= 0 {
				s.marker(s.head)
				s.head = s.head[:0]
			}
		}
		if i < 0 {
			break
		}
		s.lines++
		s.in = false
		p = p[i+1:]
	}
	return n, nil
}

// marker takes the start of line lines+1 and moves through the block.
func (s *Scanner) marker(line []byte) {
	switch {
	case is(line, '<'):
		s.open, s.middle = s.lines+1, false
	case s.open == 0:
	case is(line, '='):
		s.middle = true
	case is(line, '>'):
		if s.middle {
			s.found = s.open
		}
		s.open, s.middle = 0, false
	}
}

// is reports whether line starts with git's marker of c. The outer markers
// carry a label after a space, the middle one stands alone.
func is(line []byte, c byte) bool {
	if len(line) < markerSize {
		return false
	}
	for _, b := range line[:markerSize] {
		if b != c {
			return false
		}
	}
	if len(line) == markerSize {
		return c == '='
	}
	switch line[markerSize] {
	case ' ':
		return true
	case '\r', '\t':
		return c == '='
	}
	return false
}
