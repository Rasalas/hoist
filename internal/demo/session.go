// Package demo is hoist demo (ADR 048): a throwaway sample project and a
// simulated server in one temp folder, selected by HOIST_DEMO, so the real
// commands run without any FTP or SSH server.
package demo

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"

	"github.com/rasalas/hoist/internal/app"
	"github.com/rasalas/hoist/internal/config"
	"github.com/rasalas/hoist/internal/conflict"
	"github.com/rasalas/hoist/internal/remote"
)

const (
	// EnvVar names the session folder in the demo's shell.
	EnvVar = "HOIST_DEMO"
	// Host is the only host a demo connects to; .invalid never resolves.
	Host = "demo.invalid"
	// TargetName is the target every scenario configures.
	TargetName = "demo"

	sessionFile = "hoist-demo.json"
	dirPrefix   = "hoist-demo-" // of session folders in the temp folder
	projectDir  = "acme-shop"
)

// state is hoist-demo.json: what makes a folder a demo session.
type state struct {
	Hoist    string `json:"hoist_demo"` // always "1"
	Scenario string `json:"scenario"`
	Fast     bool   `json:"fast,omitempty"`
	// Fail is a substring of a task command that fails the first time it runs.
	Fail string `json:"fail,omitempty"`
	// Removing marks a folder whose demo ended; what is left goes at the next start.
	Removing bool `json:"removing,omitempty"`
}

// Session is one demo: the folder that holds the project and the server.
type Session struct {
	Dir   string
	state state
}

// Project is the sample project's folder.
func (s *Session) Project() string { return filepath.Join(s.Dir, projectDir) }

// Scenario is the name of the session's scenario.
func (s *Session) Scenario() string { return s.state.Scenario }

// unresolved reports whether a file of the project has conflict markers.
func (s *Session) unresolved() bool {
	errFound := errors.New("found")
	return filepath.WalkDir(s.Project(), func(p string, d fs.DirEntry, err error) error {
		switch {
		case err != nil:
			return nil // a file that went away meanwhile
		case d.IsDir() && (d.Name() == ".git" || d.Name() == config.Dir || d.Name() == "vendor"):
			return fs.SkipDir
		case !d.Type().IsRegular():
			return nil
		}
		if line, err := conflict.File(p); err == nil && line > 0 {
			return errFound
		}
		return nil
	}) == errFound
}

func (s *Session) pace() pace {
	if s.state.Fast {
		return pace{}
	}
	return realistic
}

// Server opens the simulated server.
func (s *Session) Server() *Server {
	p := s.pace()
	return newServer(s.Dir, p, &taskSim{pace: p, fail: s.state.Fail, done: filepath.Join(s.Dir, "failed-once")})
}

// Open reads a session folder; a folder without hoist-demo.json is not one.
func Open(dir string) (*Session, error) {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	b, err := os.ReadFile(filepath.Join(abs, sessionFile))
	if err != nil {
		return nil, fmt.Errorf("%s=%s is not a hoist demo; unset %s", EnvVar, dir, EnvVar)
	}
	s := &Session{Dir: abs}
	if err := json.Unmarshal(b, &s.state); err != nil || s.state.Hoist != "1" {
		return nil, fmt.Errorf("%s=%s is not a hoist demo; unset %s", EnvVar, dir, EnvVar)
	}
	return s, nil
}

func (s *Session) save() error {
	b, err := json.MarshalIndent(s.state, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(s.Dir, sessionFile), b, 0o600)
}

// Attach makes rt a demo runtime when HOIST_DEMO is set: the session's server
// becomes the only dialer. A broken HOIST_DEMO refuses every connection
// instead of falling back to real servers. It returns nil without HOIST_DEMO.
func Attach(rt *app.Runtime) (*Session, error) {
	dir := rt.Getenv(EnvVar)
	if dir == "" {
		return nil, nil
	}
	s, err := Open(dir)
	if err != nil {
		rt.Dial = func(context.Context, remote.Options) (remote.Client, error) { return nil, err }
		rt.HTTP = &http.Client{Transport: refuse{err}}
		return nil, err
	}
	s.Configure(rt)
	return s, nil
}

// Configure routes everything a run could send outside this machine to the
// session: connections, HTTP requests and build tasks, plus the folders
// hoist writes outside the project.
func (s *Session) Configure(rt *app.Runtime) { s.configure(rt, s.Server()) }

func (s *Session) configure(rt *app.Runtime, srv *Server) {
	rt.Dial = func(ctx context.Context, o remote.Options) (remote.Client, error) { return dial(ctx, srv, o) }
	rt.HTTP = &http.Client{Transport: site{srv}, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	rt.RunLocal = srv.tasks.local
	// Recordings must not show who made them: deploys read "by you".
	if rt.User == "" {
		rt.User, rt.Host = "you", "your-laptop"
	}
	rt.SecretStore = nil // nothing in a demo reaches the person's keychain
	rt.CacheDir = filepath.Join(s.Dir, "cache")
	rt.TempDir = filepath.Join(s.Dir, "tmp")
	_ = os.MkdirAll(rt.TempDir, 0o700)
	prev := rt.Env()
	rt.LookupEnv = func(k string) (string, bool) {
		switch k {
		case "HOIST_KNOWN_HOSTS":
			return filepath.Join(s.Dir, "known_hosts"), true
		case "HOIST_SSH_CONFIG":
			return "none", true
		case "SSH_AUTH_SOCK":
			return "", false
		}
		return prev(k)
	}
}

func dial(ctx context.Context, srv *Server, o remote.Options) (remote.Client, error) {
	if o.Endpoint.Host != Host {
		return nil, fmt.Errorf("this is a hoist demo: it only connects to its simulated server %s, never to %s; leave the demo shell (exit) to deploy for real", Host, o.Endpoint.Host)
	}
	if err := srv.pace.step(ctx, 400*time.Millisecond); err != nil {
		return nil, err
	}
	if o.Endpoint.Protocol == remote.SSH {
		return srv, nil
	}
	return fileOnly{srv}, nil
}

// Allows refuses commands outside the sample project, so nothing in the
// demo touches the user's own projects.
func (s *Session) Allows(dir, configPath string) error {
	for _, p := range []string{dir, configPath} {
		if p == "" {
			continue
		}
		if !within(s.Project(), p) {
			return fmt.Errorf("this shell is a hoist demo (%s is set): run hoist inside %s, or leave the demo with exit", EnvVar, s.Project())
		}
	}
	return nil
}

func within(root, p string) bool {
	real := func(p string) string {
		if r, err := filepath.EvalSymlinks(p); err == nil {
			return r
		}
		return filepath.Clean(p)
	}
	rel, err := filepath.Rel(real(root), real(p))
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel)
}

// site answers HTTP requests for demo.invalid like a server that protects
// dotfiles and hands out every other file; PHP would run. Other hosts are refused.
type site struct{ srv *Server }

// webRoots are the folders demo.invalid may serve.
var webRoots = []string{"/var/www/acme-shop", "/home/demo/acme-shop/current/public"}

func (s site) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.URL.Hostname() != Host {
		return nil, fmt.Errorf("this is a hoist demo: no requests to %s", r.URL.Hostname())
	}
	status, body := http.StatusNotFound, ""
	p := path.Clean("/" + r.URL.Path)
	switch {
	case strings.Contains(p, "/."):
		status = http.StatusForbidden
	case path.Ext(p) != ".php":
		for _, root := range webRoots {
			if c, ok := s.srv.Get(root + p); ok {
				status, body = http.StatusOK, c
				break
			}
		}
	}
	return &http.Response{StatusCode: status, Status: http.StatusText(status), Proto: "HTTP/1.1", ProtoMajor: 1, ProtoMinor: 1,
		Header: http.Header{"Content-Type": {"text/html"}}, Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
}

type refuse struct{ err error }

func (r refuse) RoundTrip(*http.Request) (*http.Response, error) { return nil, r.err }
