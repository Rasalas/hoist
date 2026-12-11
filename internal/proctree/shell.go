package proctree

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
)

// Shell finds the sh local commands run with: sh on PATH, or on Windows the sh
// of Git for Windows next to git.exe.
func Shell() (string, error) { return findShell(runtime.GOOS, exec.LookPath, isFile) }

func isFile(p string) bool {
	fi, err := os.Stat(p)
	return err == nil && fi.Mode().IsRegular()
}

func findShell(goos string, lookPath func(string) (string, error), exists func(string) bool) (string, error) {
	if p, err := lookPath("sh"); err == nil {
		return p, nil
	}
	if goos != "windows" {
		return "", errors.New("local tasks need sh, and there is none on PATH")
	}
	if git, err := lookPath("git"); err == nil {
		// git.exe lives in <root>\cmd, <root>\bin or <root>\mingw64\bin.
		dir := filepath.Dir(git)
		for range 3 {
			for _, sh := range []string{filepath.Join(dir, "bin", "sh.exe"), filepath.Join(dir, "usr", "bin", "sh.exe")} {
				if exists(sh) {
					return sh, nil
				}
			}
			dir = filepath.Dir(dir)
		}
	}
	return "", errors.New("local tasks need sh: install Git for Windows (https://git-scm.com/download/win), or put a sh.exe on PATH")
}
