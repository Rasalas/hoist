package demo

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/rasalas/hoist/internal/app"
)

// hoist runs this binary in the project as a process of its own, as a person
// in the demo shell would, and returns its exit status.
func (s *Session) hoist(hup context.Context, rt *app.Runtime, args []string) (int, error) {
	find := os.Executable
	if rt.Executable != nil {
		find = rt.Executable
	}
	self, err := find()
	if err != nil {
		return 0, err
	}
	err = rt.Attached(s.child(hup, append(s.env(rt), "PATH="+rt.Getenv("PATH")), self, args...))
	var exit interface{ ExitCode() int }
	switch {
	case err == nil:
		return 0, nil
	case !errors.As(err, &exit):
		return 0, err
	case exit.ExitCode() < 0: // ended by a signal
		return app.ExitFailure, nil
	}
	return exit.ExitCode(), nil
}

// env is the environment of a program in the demo, without PATH and drop.
// SSH_AUTH_SOCK stays for git; the demo's dialer never uses an agent.
func (s *Session) env(rt *app.Runtime, drop ...string) []string {
	drop = append(drop, "PATH", EnvVar, "HOIST_KNOWN_HOSTS", "HOIST_SSH_CONFIG", "HOIST_CACHE_DIR")
	var env []string
	for _, kv := range os.Environ() {
		if k, _, _ := strings.Cut(kv, "="); !slices.Contains(drop, strings.ToUpper(k)) {
			env = append(env, kv)
		}
	}
	return append(env, EnvVar+"="+s.Dir, "HOIST_KNOWN_HOSTS="+filepath.Join(s.Dir, "known_hosts"), "HOIST_SSH_CONFIG=none",
		"HOIST_CACHE_DIR="+filepath.Join(s.Dir, "cache"))
}

// child is a program on the terminal, in the project. When hup ends it gets
// a hangup and time to clean up.
func (s *Session) child(hup context.Context, env []string, name string, args ...string) *exec.Cmd {
	c := exec.CommandContext(hup, name, args...)
	c.Dir, c.Env = s.Project(), env
	// A shell passes the hangup on to the command it runs.
	c.Cancel = func() error { return c.Process.Signal(syscall.SIGHUP) }
	c.WaitDelay = 10 * time.Second
	if runtime.GOOS == "windows" {
		// A closed console told every process in it; give them time to clean
		// up, then Attached's job object ends what is left.
		c.Cancel = func() error { return nil }
		c.WaitDelay = 2500 * time.Millisecond
	}
	return c
}

// shell is the command that starts the user's shell in the project, with
// HOIST_DEMO set and this hoist first on PATH.
func (s *Session) shell(hup context.Context, rt *app.Runtime, norc bool) (*exec.Cmd, error) {
	bin := filepath.Join(s.Dir, "bin")
	if err := installSelf(bin); err != nil {
		return nil, err
	}
	env := append(s.env(rt, "PS1", "PROMPT", "ZDOTDIR"), "PATH="+bin+string(os.PathListSeparator)+rt.Getenv("PATH"))
	if runtime.GOOS == "windows" {
		sh := rt.Getenv("COMSPEC")
		if sh == "" {
			sh = "cmd.exe"
		}
		return s.child(hup, append(env, "PROMPT=(hoist demo) $P$G"), sh), nil
	}
	sh := rt.Getenv("SHELL")
	if sh == "" || norc {
		if p, err := exec.LookPath("bash"); err == nil {
			sh = p
		} else {
			sh = "/bin/sh"
		}
	}
	var args []string
	// The user's rc file may put its own folders first, with another hoist in one.
	first := "PATH='" + strings.ReplaceAll(bin, "'", `'\''`) + "':\"$PATH\"\n"
	switch name := filepath.Base(sh); {
	case norc && name == "bash":
		args = []string{"--norc", "--noprofile"}
		env = append(env, `PS1=(hoist demo) \W $ `)
	case norc:
		env = append(env, "PS1=(hoist demo) $ ")
	case name == "bash":
		rc := filepath.Join(s.Dir, "bashrc")
		if err := os.WriteFile(rc, []byte("[ -f ~/.bashrc ] && . ~/.bashrc\n"+first+"PS1=\"(hoist demo) $PS1\"\n"), 0o600); err != nil {
			return nil, err
		}
		args = []string{"--rcfile", rc}
	case name == "zsh":
		zd := filepath.Join(s.Dir, "zsh")
		if err := os.MkdirAll(zd, 0o700); err != nil {
			return nil, err
		}
		files := map[string]string{
			".zshenv": "[ -f \"$HOME/.zshenv\" ] && . \"$HOME/.zshenv\"\n",
			".zshrc":  "ZDOTDIR=\"$HOME\"\n[ -f \"$HOME/.zshrc\" ] && . \"$HOME/.zshrc\"\n" + first + "PROMPT=\"(hoist demo) $PROMPT\"\n",
		}
		for n, c := range files {
			if err := os.WriteFile(filepath.Join(zd, n), []byte(c), 0o600); err != nil {
				return nil, err
			}
		}
		env = append(env, "ZDOTDIR="+zd)
	}
	return s.child(hup, env, sh, args...), nil
}

// installSelf puts the running hoist into bin, so the shell runs this
// version whatever else is on PATH.
func installSelf(bin string) error {
	self, err := os.Executable()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(bin, 0o755); err != nil {
		return err
	}
	name := "hoist"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	dst := filepath.Join(bin, name)
	if runtime.GOOS != "windows" {
		return os.Symlink(self, dst)
	}
	if err := os.Link(self, dst); err == nil {
		return nil
	}
	in, err := os.Open(self)
	if err != nil {
		return err
	}
	defer in.Close()
	f, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o755)
	if err != nil {
		return err
	}
	if _, err := io.Copy(f, in); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}
