//go:build !windows

package private

import (
	"fmt"
	"os"
)

func mkdir(dir string) error { return os.Mkdir(dir, 0o700) }

func openFile(name string, flag int) (*os.File, error) { return os.OpenFile(name, flag, 0o600) }

func perm(dir bool) os.FileMode {
	if dir {
		return 0o700
	}
	return 0o600
}

func ensure(p string, dir bool) error {
	if check(p, dir) == nil {
		return nil
	}
	return os.Chmod(p, perm(dir))
}

func check(p string, dir bool) error {
	fi, err := os.Stat(p)
	if err != nil {
		return err
	}
	if fi.Mode().Perm() != perm(dir) {
		return fmt.Errorf("%s: mode %v, want %v: %w", p, fi.Mode().Perm(), perm(dir), ErrNotPrivate)
	}
	return nil
}
