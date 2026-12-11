package proctree

import (
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestFindShell(t *testing.T) {
	root := filepath.Join("C:", "Program Files", "Git")
	files := map[string]bool{filepath.Join(root, "bin", "sh.exe"): true}
	exists := func(p string) bool { return files[p] }
	look := func(paths map[string]string) func(string) (string, error) {
		return func(name string) (string, error) {
			if p, ok := paths[name]; ok {
				return p, nil
			}
			return "", exec.ErrNotFound
		}
	}
	for _, c := range []struct {
		goos  string
		paths map[string]string
		want  string
	}{
		{"linux", map[string]string{"sh": "/bin/sh"}, "/bin/sh"},
		{"windows", map[string]string{"sh": `C:\tools\sh.exe`, "git": filepath.Join(root, "cmd", "git.exe")}, `C:\tools\sh.exe`},
		{"windows", map[string]string{"git": filepath.Join(root, "cmd", "git.exe")}, filepath.Join(root, "bin", "sh.exe")},
		{"windows", map[string]string{"git": filepath.Join(root, "mingw64", "bin", "git.exe")}, filepath.Join(root, "bin", "sh.exe")},
		{"windows", map[string]string{"git": filepath.Join(root, "bin", "git.exe")}, filepath.Join(root, "bin", "sh.exe")},
	} {
		got, err := findShell(c.goos, look(c.paths), exists)
		if err != nil || got != c.want {
			t.Errorf("%s %v: %q, %v; want %q", c.goos, c.paths, got, err, c.want)
		}
	}
	files = map[string]bool{filepath.Join(root, "usr", "bin", "sh.exe"): true}
	if got, _ := findShell("windows", look(map[string]string{"git": filepath.Join(root, "cmd", "git.exe")}), exists); got != filepath.Join(root, "usr", "bin", "sh.exe") {
		t.Errorf("usr/bin: %q", got)
	}
	if _, err := findShell("windows", look(nil), exists); err == nil || !strings.Contains(err.Error(), "Git for Windows") {
		t.Errorf("no sh, no git: %v", err)
	}
	if _, err := findShell("linux", look(nil), exists); err == nil {
		t.Error("no sh on Unix must fail")
	}
}
