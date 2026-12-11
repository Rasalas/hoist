package gitdiff

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"

	"github.com/rasalas/hoist/internal/private"
)

// Labels name the three sides in conflict markers.
type Labels struct{ Ours, Base, Theirs string }

// MergeFile merges theirs into ours with git merge-file. Without a base
// (base nil) the sides are merged against an empty file, so only the regions
// where they differ become conflicts. conflicts is 0 for a clean merge.
func MergeFile(ours, base, theirs []byte, l Labels) (merged []byte, conflicts int, err error) {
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
