package gitdiff

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"

	"github.com/rasalas/hoist/internal/eol"
	"github.com/rasalas/hoist/internal/private"
)

// Labels name the three sides in conflict markers.
type Labels struct{ Ours, Base, Theirs string }

// MergeFile merges theirs into ours with git merge-file. Without a base
// (base nil) the sides are merged against an empty file, so only the regions
// where they differ become conflicts. conflicts is 0 for a clean merge. Text
// is merged whatever its line endings, and the result has those of ours (ADR 054).
func MergeFile(ours, base, theirs []byte, l Labels) (merged []byte, conflicts int, err error) {
	if !eol.Of(ours).Text() || !eol.Of(base).Text() || !eol.Of(theirs).Text() {
		return mergeFile(ours, base, theirs, l)
	}
	if merged, conflicts, err = mergeFile(eol.ToLF(ours), eol.ToLF(base), eol.ToLF(theirs), l); err != nil {
		return nil, 0, err
	}
	like := ours
	for _, b := range [][]byte{base, theirs} {
		if eol.Of(like).Style() == "" {
			like = b
		}
	}
	merged, err = KeepLineEndings(merged, like)
	return merged, conflicts, err
}

// KeepLineEndings returns text with the line endings of like: its one style,
// or, when like mixes them, line by line, so that only changed lines differ
// from it. Without line endings in like, text stays as it is.
func KeepLineEndings(text, like []byte) ([]byte, error) {
	to := eol.Of(like)
	if !to.Text() || !eol.Of(text).Text() {
		return text, nil
	}
	switch to.Style() {
	case eol.LF:
		return eol.ToLF(text), nil
	case eol.CRLF:
		return eol.FromLF(eol.ToLF(text)), nil
	case eol.Mixed:
		return keepMixed(eol.ToLF(text), like)
	}
	return text, nil
}

var hunkRE = regexp.MustCompile(`(?m)^@@ -(\d+)(?:,(\d+))? \+(\d+)(?:,(\d+))? @@`)

// keepMixed gives each line of text the line ending of its counterpart in
// like; added lines take the ending of the line before them.
func keepMixed(text, like []byte) ([]byte, error) {
	d, err := diffFiles(eol.ToLF(like), text, 0)
	if err != nil {
		return nil, err
	}
	var from []int // the line of like each line of text corresponds to, -1 for added ones
	old := 0
	same := func(until int) {
		for ; old < until; old++ {
			from = append(from, old)
		}
	}
	for _, m := range hunkRE.FindAllStringSubmatch(d, -1) {
		start, del, add := atoi(m[1], 0), atoi(m[2], 1), atoi(m[4], 1)
		if del > 0 {
			start-- // 1-based; a pure insertion names the line before it
		}
		same(start)
		for i := range add {
			if i < del {
				from = append(from, start+i)
			} else {
				from = append(from, -1)
			}
		}
		old = start + del
	}
	likeLines, lines := bytes.SplitAfter(like, []byte("\n")), bytes.SplitAfter(text, []byte("\n"))
	same(len(likeLines))
	var out []byte
	crlf := bytes.HasSuffix(likeLines[0], []byte("\r\n"))
	for i, line := range lines {
		if i < len(from) && from[i] >= 0 && from[i] < len(likeLines) && bytes.HasSuffix(likeLines[from[i]], []byte("\n")) {
			crlf = bytes.HasSuffix(likeLines[from[i]], []byte("\r\n"))
		}
		if crlf {
			line = eol.FromLF(line)
		}
		out = append(out, line...)
	}
	return out, nil
}

func atoi(s string, empty int) int {
	if s == "" {
		return empty
	}
	n, _ := strconv.Atoi(s)
	return n
}

func mergeFile(ours, base, theirs []byte, l Labels) (merged []byte, conflicts int, err error) {
	dir, err := private.MkdirTemp("", "hoist-merge-")
	if err != nil {
		return nil, 0, err
	}
	defer os.RemoveAll(dir)
	for name, data := range map[string][]byte{"ours": ours, "base": base, "theirs": theirs} {
		if err := private.WriteFile(filepath.Join(dir, name), data); err != nil {
			return nil, 0, err
		}
	}
	cmd := exec.Command("git", "merge-file", "-p", "-L", l.Ours, "-L", l.Base, "-L", l.Theirs, "ours", "base", "theirs")
	cmd.Dir = dir
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	err = cmd.Run()
	var ee *exec.ExitError
	switch {
	case err == nil:
		return out.Bytes(), 0, nil
	case errors.As(err, &ee) && ee.ExitCode() > 0 && ee.ExitCode() < 128:
		return out.Bytes(), ee.ExitCode(), nil
	}
	return nil, 0, fmt.Errorf("git merge-file: %v %s", err, bytes.TrimSpace(errb.Bytes()))
}

// Unmergeable reports why content should not be merged line by line: NUL
// bytes (binary), or lines longer than 1000 bytes in a file of at least 1 KiB
// (minified), where conflict markers would be useless. "" means mergeable.
func Unmergeable(b []byte) string {
	if bytes.IndexByte(b, 0) >= 0 {
		return "binary"
	}
	if len(b) < 1024 {
		return ""
	}
	for rest := b; len(rest) > 0; {
		i := bytes.IndexByte(rest, '\n')
		if i < 0 {
			i = len(rest)
		}
		if i > 1000 {
			return "minified"
		}
		if i == len(rest) {
			break
		}
		rest = rest[i+1:]
	}
	return ""
}
