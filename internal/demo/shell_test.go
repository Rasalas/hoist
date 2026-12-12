package demo

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/rasalas/hoist/internal/app"
)

// The rc file of a user who installed hoist puts that hoist first on PATH.
func TestShellRunsThisHoistAfterTheUsersRC(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("cmd.exe reads no rc file")
	}
	for _, name := range []string{"bash", "zsh"} {
		t.Run(name, func(t *testing.T) {
			sh, err := exec.LookPath(name)
			if err != nil {
				t.Skip(err)
			}
			home := t.TempDir()
			other := filepath.Join(home, "bin")
			if err := os.Mkdir(other, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(other, "hoist"), []byte("#!/bin/sh\n"), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(home, "."+name+"rc"), []byte("export PATH=\""+other+":$PATH\"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			s := &Session{Dir: filepath.Join(t.TempDir(), "it's a demo")}
			if err := os.MkdirAll(s.Project(), 0o755); err != nil {
				t.Fatal(err)
			}
			rt := &app.Runtime{LookupEnv: func(k string) (string, bool) {
				if k == "SHELL" {
					return sh, true
				}
				return os.LookupEnv(k)
			}}
			c, err := s.shell(context.Background(), rt, false)
			if err != nil {
				t.Fatal(err)
			}
			c.Args = append(c.Args, "-i", "-c", "command -v hoist")
			c.Env = append(c.Env, "HOME="+home)
			out, err := c.Output()
			if got, want := strings.TrimSpace(string(out)), filepath.Join(s.Dir, "bin", "hoist"); err != nil || got != want {
				t.Errorf("hoist is %q, want %q: %v", got, want, err)
			}
		})
	}
}
