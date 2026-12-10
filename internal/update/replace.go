package update

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// ErrNotWritable means the folder of the binary cannot take a new file.
var ErrNotWritable = errors.New("not writable")

// Replace puts bin in place of the executable exe: written to a temp file
// in the same folder, then renamed over it, so exe is always whole. On
// Windows the running exe cannot be replaced, so it is renamed aside to
// exe.old first; CleanOld removes that on the next start.
func Replace(exe string, bin []byte, goos string) error {
	dir := filepath.Dir(exe)
	f, err := os.CreateTemp(dir, ".hoist-update-*")
	if err != nil {
		if errors.Is(err, os.ErrPermission) {
			return fmt.Errorf("%s is %w", dir, ErrNotWritable)
		}
		return err
	}
	tmp := f.Name()
	defer os.Remove(tmp) // gone after the rename; left only on failure
	if _, err := f.Write(bin); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Chmod(tmp, 0o755); err != nil {
		return err
	}
	if goos != "windows" {
		return os.Rename(tmp, exe)
	}
	old := exe + ".old"
	_ = os.Remove(old)
	if err := os.Rename(exe, old); err != nil {
		return err
	}
	if err := os.Rename(tmp, exe); err != nil {
		_ = os.Rename(old, exe)
		return err
	}
	return nil
}

// Writable reports whether a new binary can be put next to exe.
func Writable(exe string) error {
	f, err := os.CreateTemp(filepath.Dir(exe), ".hoist-update-*")
	if err != nil {
		if errors.Is(err, os.ErrPermission) {
			return fmt.Errorf("%s is %w", filepath.Dir(exe), ErrNotWritable)
		}
		return err
	}
	f.Close()
	return os.Remove(f.Name())
}

// CleanOld removes the binary an update on Windows set aside.
func CleanOld(exe string) { _ = os.Remove(exe + ".old") }
