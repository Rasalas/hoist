package gitdiff

import (
	"bytes"
	"hash/maphash"

	"github.com/rasalas/hoist/internal/eol"
)

// maxEdits bounds the diff search; beyond it counts are estimated.
const maxEdits = 4000

// Count returns how many lines turning a into b adds and removes, like the
// numbers of git diff --numstat, except that CRLF and LF count as the same
// line ending (ADR 054). ok is false for binary content (a NUL byte
// in the first 8 KiB of either side).
func Count(a, b []byte) (add, del int, ok bool) {
	if isBinary(a) || isBinary(b) {
		return 0, 0, false
	}
	x, y := hashLines(eol.ToLF(a)), hashLines(eol.ToLF(b))
	// Common prefix and suffix cost nothing and are the usual case.
	for len(x) > 0 && len(y) > 0 && x[0] == y[0] {
		x, y = x[1:], y[1:]
	}
	for len(x) > 0 && len(y) > 0 && x[len(x)-1] == y[len(y)-1] {
		x, y = x[:len(x)-1], y[:len(y)-1]
	}
	d := editDistance(x, y)
	// d = adds + dels and len(y)-len(x) = adds - dels.
	return (d + len(y) - len(x)) / 2, (d - len(y) + len(x)) / 2, true
}

func isBinary(b []byte) bool { return bytes.IndexByte(b[:min(len(b), 8<<10)], 0) >= 0 }

var seed = maphash.MakeSeed()

func hashLines(b []byte) []uint64 {
	if len(b) == 0 {
		return nil
	}
	n := bytes.Count(b, []byte{'\n'})
	if b[len(b)-1] != '\n' {
		n++
	}
	out := make([]uint64, 0, n)
	for len(b) > 0 {
		i := bytes.IndexByte(b, '\n')
		if i < 0 {
			i = len(b) - 1
		}
		out = append(out, maphash.Bytes(seed, b[:i+1]))
		b = b[i+1:]
	}
	return out
}

// editDistance is the length of the shortest insert/delete script (Myers).
func editDistance(a, b []uint64) int {
	n, m := len(a), len(b)
	if n == 0 || m == 0 {
		return n + m
	}
	limit := min(n+m, maxEdits)
	off := limit + 1
	v := make([]int, 2*limit+3)
	for d := 0; d <= limit; d++ {
		for k := -d; k <= d; k += 2 {
			var x int
			if k == -d || (k != d && v[off+k-1] < v[off+k+1]) {
				x = v[off+k+1]
			} else {
				x = v[off+k-1] + 1
			}
			y := x - k
			for x < n && y < m && a[x] == b[y] {
				x, y = x+1, y+1
			}
			v[off+k] = x
			if x >= n && y >= m {
				return d
			}
		}
	}
	return n + m // too different to be worth the search: count every line
}
