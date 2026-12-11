package private

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestCreatesOwnerOnly(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "a", "b")
	if err := MkdirAll(dir); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(dir, "f")
	if err := WriteFile(file, []byte("x")); err != nil {
		t.Fatal(err)
	}
	f, err := OpenFile(filepath.Join(dir, "log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{"one\n", "two\n"} {
		if _, err := f.WriteString(s); err != nil {
			t.Fatal(err)
		}
	}
	f.Close()
	if b, _ := os.ReadFile(filepath.Join(dir, "log")); string(b) != "one\ntwo\n" {
		t.Errorf("appended %q", b)
	}
	tmp, err := MkdirTemp(dir, "t-*")
	if err != nil {
		t.Fatal(err)
	}
	if err := Mkdir(filepath.Join(dir, "c")); err != nil {
		t.Fatal(err)
	}
	if err := Mkdir(filepath.Join(dir, "c")); !errors.Is(err, os.ErrExist) {
		t.Errorf("second Mkdir: %v", err)
	}
	if _, err := OpenFile(file, os.O_CREATE|os.O_EXCL|os.O_WRONLY); !errors.Is(err, os.ErrExist) {
		t.Errorf("O_EXCL on an existing file: %v", err)
	}
	for _, p := range []string{filepath.Join(root, "a"), dir, file, filepath.Join(dir, "log"), tmp, filepath.Join(dir, "c")} {
		if err := Check(p); err != nil {
			t.Error(err)
		}
	}
	if runtime.GOOS == "windows" {
		// Files others create inside inherit the folder's entries.
		plain := filepath.Join(dir, "plain")
		if err := os.WriteFile(plain, nil, 0o644); err != nil {
			t.Fatal(err)
		}
		if err := Check(plain); err != nil {
			t.Error(err)
		}
	}
}

func TestRepairsAnExistingFolderAndFile(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "shared")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(dir, "f")
	if err := os.WriteFile(file, []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := Check(dir); !errors.Is(err, ErrNotPrivate) {
		t.Fatalf("a plain folder passes Check: %v", err)
	}
	if err := MkdirAll(dir); err != nil || Check(dir) == nil {
		t.Fatalf("MkdirAll changed an existing folder: %v", err)
	}
	if err := Root(dir); err != nil {
		t.Fatal(err)
	}
	if err := WriteFile(file, []byte("new")); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{dir, file} {
		if err := Check(p); err != nil {
			t.Error(err)
		}
	}
	if b, _ := os.ReadFile(file); string(b) != "new" {
		t.Errorf("content %q", b)
	}
}

func TestLongPaths(t *testing.T) {
	dir := t.TempDir()
	for len(dir) < 300 {
		dir = filepath.Join(dir, "a-rather-long-folder-name")
	}
	if err := MkdirAll(dir); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(dir, "f")
	if err := WriteFile(file, []byte("x")); err != nil {
		t.Fatal(err)
	}
	if err := Check(file); err != nil {
		t.Error(err)
	}
}
