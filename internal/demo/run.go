package demo

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"

	"github.com/rasalas/hoist/internal/app"
)

// Options are the flags of hoist demo.
type Options struct {
	Scenario string
	Fast     bool // no simulated latency
	Keep     bool // keep the folder after the shell ends
	NoRC     bool // a shell without the user's rc files (recordings, agents)
	// Hangup ends the shell with SIGHUP when it is done (a closed terminal); nil never does.
	Hangup context.Context
}

// Run is hoist demo: without a scenario it lists them; with one it sets up
// a session and starts a shell in its project, then removes the folder.
func Run(ctx context.Context, a *app.App, o Options) error {
	out := a.Out
	if a.RT.Getenv(EnvVar) != "" {
		return app.Usage(ErrNested)
	}
	if o.Scenario == "" {
		list(out)
		return nil
	}
	sc, ok := Find(o.Scenario)
	if !ok {
		return app.Usagef("unknown demo scenario %q; hoist demo lists them", o.Scenario)
	}
	if a.RT.Attached == nil {
		return app.Usagef("hoist demo starts a shell and needs a terminal")
	}
	out.Emit(app.Header{Command: "demo", Context: []string{sc.Name}})
	out.Emit(app.Busy{Text: "Setting up the sample project and the simulated server", Ellipsis: true})
	removeStale(a.RT.TempDir)
	s, err := Setup(ctx, a.RT, a.RT.TempDir, sc, o.Fast)
	out.Emit(app.Idle{})
	if err != nil {
		return app.Failure(err)
	}
	if !o.Keep {
		defer func() {
			if err := s.remove(); err != nil {
				out.Emit(app.Warn{Text: "could not remove the demo folder " + s.Dir + " (" + err.Error() + "); the next hoist demo removes what is left", Now: true})
			}
		}()
	}
	intro(out, s, sc, o)
	hup := o.Hangup
	if hup == nil {
		hup = context.Background()
	}
	cmd, err := s.shell(hup, a.RT, o.NoRC)
	if err != nil {
		return app.Failure(err)
	}
	_ = a.RT.Attached(cmd) // the shell's exit status is the last command's
	if hup.Err() != nil {
		return app.Silent(app.ExitAbort)
	}
	out.Emit(app.Line{})
	if o.Keep {
		out.Emit(app.Pass{Text: "Kept the demo in " + s.Dir})
		out.Emit(app.Info{Text: "Continue with: cd " + s.Project() + " && " + EnvVar + "=" + s.Dir + " hoist status", Now: true})
	} else {
		out.Emit(app.Pass{Text: "Left the demo and removed its folder"})
	}
	return nil
}

func list(out app.Output) {
	out.Emit(app.Header{Command: "demo", Context: []string{"scenarios"}})
	w := 0
	for _, sc := range Scenarios() {
		w = max(w, len(sc.Name))
	}
	for _, sc := range Scenarios() {
		out.Emit(app.Line{Text: fmt.Sprintf("  %-*s  %s", w, sc.Name, sc.Summary)})
	}
	out.Emit(app.Line{})
	out.Emit(app.Remark{Text: "hoist demo <scenario> [--fast] [--keep] [--norc]: a sample project and a simulated server in a temp folder, " +
		"and a shell in that project. Nothing reaches the network; exit removes the folder."})
}

func intro(out app.Output, s *Session, sc Scenario, o Options) {
	notes := []app.Note{
		{Tone: app.ToneText, Text: []string{sc.Summary}},
		{Tone: app.ToneMuted, Text: []string{"project " + s.Project()}},
		{Tone: app.ToneMuted, Text: []string{"server demo.invalid, simulated on this machine; nothing reaches the network"}},
	}
	for _, t := range sc.Try {
		notes = append(notes, app.Note{Tone: app.ToneText, Text: []string{"try  " + t}})
	}
	for _, t := range sc.Then {
		notes = append(notes, app.Note{Tone: app.ToneMuted, Text: []string{"then " + t}})
	}
	leave := "exit leaves the demo and deletes its folder"
	if o.Keep {
		leave = "exit leaves the demo; the folder stays (--keep)"
	}
	notes = append(notes, app.Note{Tone: app.ToneMuted, Text: []string{leave}})
	out.Emit(app.Message{Kind: app.MessagePlan, Title: []string{"Demo", sc.Name}, Notes: notes})
}

// shell is the command that starts the user's shell in the project, with
// HOIST_DEMO set and this hoist first on PATH.
func (s *Session) shell(hup context.Context, rt *app.Runtime, norc bool) (*exec.Cmd, error) {
	bin := filepath.Join(s.Dir, "bin")
	if err := installSelf(bin); err != nil {
		return nil, err
	}
	// SSH_AUTH_SOCK stays for git in the shell; the demo's dialer never uses an agent.
	env := []string{}
	for _, kv := range os.Environ() {
		k, _, _ := strings.Cut(kv, "=")
		switch strings.ToUpper(k) {
		case "PATH", EnvVar, "HOIST_KNOWN_HOSTS", "HOIST_SSH_CONFIG", "HOIST_CACHE_DIR", "PS1", "PROMPT", "ZDOTDIR":
			continue
		}
		env = append(env, kv)
	}
	env = append(env, EnvVar+"="+s.Dir, "HOIST_KNOWN_HOSTS="+filepath.Join(s.Dir, "known_hosts"), "HOIST_SSH_CONFIG=none",
		"HOIST_CACHE_DIR="+filepath.Join(s.Dir, "cache"), "PATH="+bin+string(os.PathListSeparator)+rt.Getenv("PATH"))
	if runtime.GOOS == "windows" {
		sh := rt.Getenv("COMSPEC")
		if sh == "" {
			sh = "cmd.exe"
		}
		c := exec.CommandContext(hup, sh)
		c.Dir, c.Env = s.Project(), append(env, "PROMPT=(hoist demo) $P$G")
		// A closed console told every process in it; give them time to clean
		// up, then Attached's job object ends what is left.
		c.Cancel = func() error { return nil }
		c.WaitDelay = 2500 * time.Millisecond
		return c, nil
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
	c := exec.CommandContext(hup, sh, args...)
	c.Dir, c.Env = s.Project(), env
	// The shell passes the hangup on to the command it runs; Windows can only kill.
	c.Cancel = func() error {
		if runtime.GOOS == "windows" {
			return c.Process.Kill()
		}
		return c.Process.Signal(syscall.SIGHUP)
	}
	c.WaitDelay = 10 * time.Second
	return c, nil
}

// remove deletes the session folder. The session file is marked first and
// goes last, so the next start finds a folder Windows kept (a process still
// works in it) and removes it then.
func (s *Session) remove() error {
	s.state.Removing = true
	_ = s.save()
	err := removeExcept(s.Dir, sessionFile)
	// On Windows, processes the shell's job just ended may still hold files.
	for i := 0; err != nil && runtime.GOOS == "windows" && i < 10; i++ {
		time.Sleep(100 * time.Millisecond)
		err = removeExcept(s.Dir, sessionFile)
	}
	if err != nil {
		return err
	}
	return os.RemoveAll(s.Dir)
}

// removeExcept removes everything in dir but keep.
func removeExcept(dir, keep string) error {
	es, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	var errs []error
	for _, e := range es {
		if e.Name() != keep {
			errs = append(errs, os.RemoveAll(filepath.Join(dir, e.Name())))
		}
	}
	return errors.Join(errs...)
}

// removeStale removes what earlier demos in parent left while removing their
// folder: only hoist-demo-* folders whose session file says so.
func removeStale(parent string) {
	if parent == "" {
		parent = os.TempDir()
	}
	dirs, _ := filepath.Glob(filepath.Join(parent, dirPrefix+"*"))
	for _, d := range dirs {
		if fi, err := os.Lstat(d); err != nil || !fi.IsDir() {
			continue
		}
		s, err := Open(d)
		if err != nil || !s.state.Removing {
			continue
		}
		if removeExcept(d, sessionFile) == nil {
			_ = os.RemoveAll(d)
		}
	}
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
