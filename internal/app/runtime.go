// Package app holds hoist's use cases without Cobra, Lip Gloss or package
// state (ADR 026, 028). What a run needs from its process comes in a
// Runtime; what it shows goes to an Output, what it asks to an Interactor.
package app

import (
	"context"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"time"

	"github.com/rasalas/hoist/internal/realpath"
	"github.com/rasalas/hoist/internal/remote"
	"github.com/rasalas/hoist/internal/secret"
	"github.com/rasalas/hoist/internal/task"
)

// Runtime is what one run of hoist gets from its process. Tests build one
// with buffers, a fake terminal and an in-memory dialer.
type Runtime struct {
	Stdout, Stderr io.Writer
	Dir            string // working directory: config search and relative paths
	// LookupEnv reads the environment; nil means the process environment.
	LookupEnv func(string) (string, bool)
	StdinTTY  bool
	StdoutTTY bool
	// Size reports the terminal's width and height; 0 when unknown.
	Size func() (width, height int)
	Dial func(context.Context, remote.Options) (remote.Client, error)
	Now  func() time.Time
	// TempDir holds private temp folders (hoist edit); "" means os.TempDir.
	TempDir string
	// Line and YesNo ask on the terminal; Secrets asks for passwords and host keys.
	Line    func(question string) (string, error)
	YesNo   func(question string, def bool) (bool, error)
	Secrets Secrets
	// SecretStore is the system's credential store for keychain: references
	// and saved passwords; nil means none (tests, the demo).
	SecretStore secret.Store
	Version     string
	// Release marks a binary from a release archive, which hoist update may replace.
	Release bool
	// Executable finds the running binary; nil means os.Executable.
	Executable func() (string, error)
	// Host and PID name this run in the deploy lock; "" and 0 mean the process's own.
	Host string
	PID  int
	// User names who deploys in markers and the lock; "" means the CI actor or the OS account.
	User string
	// HTTP fetches the target's url for hoist doctor and talks to the PHP
	// agent; nil means a default client.
	HTTP *http.Client
	// AgentWait is how long a broken-off request to the PHP agent may take
	// to show up in its status file (ADR 052); 0 means a minute.
	AgentWait time.Duration
	// CacheDir holds build checkouts and caches; "" means $HOIST_CACHE_DIR,
	// else hoist/ in the user cache folder. Tests set it.
	CacheDir string
	// RetryDelays are the waits before each new attempt after a transient
	// network error, for reads and phase-1 uploads; nil means the defaults.
	RetryDelays []time.Duration
	// AgentHint is how long an SSH agent signature may take before hoist
	// says it is waiting for the agent; 0 means 2 seconds.
	AgentHint time.Duration
	// RunLocal runs build tasks on this machine; nil runs them with sh.
	RunLocal task.RunLocalFunc
	// Attached runs an interactive program on the terminal (hoist demo's
	// shell) and ends what it leaves running; nil when there is none.
	Attached func(*exec.Cmd) error
	// TerminalGone closes its channel when the terminal goes away without a
	// hangup (a closed Windows console) until stop closes; nil never does.
	TerminalGone func(stop <-chan struct{}) <-chan struct{}
	// HangupExit ends the process with this status when a run has not ended
	// HangupDeadline after a hangup (Windows kills it soon anyway); nil waits.
	HangupExit     func(code int)
	HangupDeadline time.Duration
}

// cacheDir is the folder of build checkouts and caches, its links resolved
// like the project's paths.
func (rt *Runtime) cacheDir() (string, error) {
	if rt.CacheDir != "" {
		return realpath.Dir(rt.CacheDir), nil
	}
	if v := rt.Getenv("HOIST_CACHE_DIR"); v != "" {
		return realpath.Dir(v), nil
	}
	d, err := os.UserCacheDir()
	if err != nil {
		return "", err
	}
	return realpath.Dir(filepath.Join(d, "hoist")), nil
}

// Getenv reads one variable of the runtime's environment.
func (rt *Runtime) Getenv(k string) string {
	v, _ := rt.Env()(k)
	return v
}

// Env is the runtime's environment lookup.
func (rt *Runtime) Env() func(string) (string, bool) {
	if rt.LookupEnv == nil {
		return os.LookupEnv
	}
	return rt.LookupEnv
}

// sshConfig is the ssh_config file SSH logins read: $HOIST_SSH_CONFIG
// ("none" turns it off), else ~/.ssh/config.
func (rt *Runtime) sshConfig() string {
	if v := rt.Getenv("HOIST_SSH_CONFIG"); v != "" {
		if v == "none" {
			return ""
		}
		return v
	}
	home := rt.Getenv("HOME")
	if home == "" {
		home, _ = os.UserHomeDir()
	}
	if home == "" {
		return ""
	}
	return filepath.Join(home, ".ssh", "config")
}

// newResolver resolves secrets with the runtime's environment (env:VAR).
func (rt *Runtime) newResolver(p secret.Prompter, warn func(string)) *secret.Resolver {
	r := secret.NewResolver(p, warn)
	r.Getenv = rt.Env()
	r.Store = rt.SecretStore
	return r
}

func (rt *Runtime) now() time.Time {
	if rt.Now == nil {
		return time.Now()
	}
	return rt.Now()
}

func (rt *Runtime) host() string {
	if rt.Host != "" {
		return rt.Host
	}
	h, _ := os.Hostname()
	return h
}

func (rt *Runtime) pid() int {
	if rt.PID != 0 {
		return rt.PID
	}
	return os.Getpid()
}
