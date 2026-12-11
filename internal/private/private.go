// Package private creates the files and folders only their owner may read:
// backups, snapshots, plans, pulls, caches and task logs. On Unix that is
// mode 0700/0600; on Windows a protected DACL that grants the current user
// and SYSTEM, inherited by what is created inside (ADR 050).
package private

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
)

// Root creates dir like MkdirAll and makes it owner-only again when it
// existed: for the folders hoist reuses between runs.
func Root(dir string) error {
	if err := MkdirAll(dir); err != nil {
		return err
	}
	return Ensure(dir)
}

// MkdirAll creates dir and its missing parents owner-only; folders that
// exist stay as they are.
func MkdirAll(dir string) error {
	if fi, err := os.Stat(dir); err == nil {
		if fi.IsDir() {
			return nil
		}
		return &fs.PathError{Op: "mkdir", Path: dir, Err: syscall.ENOTDIR}
	}
	if parent := filepath.Dir(dir); parent != dir {
		if err := MkdirAll(parent); err != nil {
			return err
		}
	}
	if err := mkdir(dir); err != nil {
		if fi, serr := os.Stat(dir); serr == nil && fi.IsDir() {
			return nil
		}
		return err
	}
	return nil
}

// Mkdir creates one owner-only folder; it fails when dir exists.
func Mkdir(dir string) error { return mkdir(dir) }

// MkdirTemp is os.MkdirTemp with an owner-only folder.
func MkdirTemp(dir, pattern string) (string, error) {
	d, err := os.MkdirTemp(dir, pattern)
	if err != nil {
		return "", err
	}
	if err := Ensure(d); err != nil {
		_ = os.Remove(d)
		return "", err
	}
	return d, nil
}

// OpenFile is os.OpenFile with mode 0600 or the owner-only DACL. A file that
// existed is made owner-only too when flag has O_CREATE.
func OpenFile(name string, flag int) (*os.File, error) {
	_, err := os.Lstat(name)
	existed := err == nil
	f, err := openFile(name, flag)
	if err != nil {
		return nil, err
	}
	if existed && flag&os.O_CREATE != 0 {
		if err := Ensure(name); err != nil {
			f.Close()
			return nil, err
		}
	}
	return f, nil
}

// WriteFile is os.WriteFile for an owner-only file.
func WriteFile(name string, data []byte) error {
	f, err := OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_TRUNC)
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	return err
}

// Ensure makes an existing file or folder owner-only unless it already is.
func Ensure(p string) error {
	fi, err := os.Stat(p)
	if err != nil {
		return err
	}
	return ensure(p, fi.IsDir())
}

// Check reports why p is not owner-only, or nil when it is.
func Check(p string) error {
	fi, err := os.Stat(p)
	if err != nil {
		return err
	}
	return check(p, fi.IsDir())
}

// ErrNotPrivate is the error Check wraps when a path is not owner-only.
var ErrNotPrivate = errors.New("not owner-only")
