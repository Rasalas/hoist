package cmd

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/rasalas/hoist/internal/remote"
	"github.com/rasalas/hoist/internal/remote/remotetest"
)

// errClosed is what a session reports after its connection was closed under it.
var errClosed = errors.New("use of closed network connection")

// stall is a server whose call number at (0 is the dial) waits until the run
// ends and then fails like a closed connection. The terminal goes away when
// it starts waiting, which cancels the run as a hangup does.
type stall struct {
	t     *testing.T
	at    int32
	calls atomic.Int32
	hit   atomic.Bool
	wrote atomic.Bool // the run wrote outside .hoist/: past the plan
	gone  chan struct{}
	once  sync.Once
}

// interruptAt routes the test's connections through a stall at call n; mem
// answers every other call (nil: the dial itself stalls).
func interruptAt(t *testing.T, n int, mem remote.Client) *stall {
	t.Helper()
	s := &stall{t: t, at: int32(n), gone: make(chan struct{})}
	rt := testRuntime(t)
	rt.TerminalGone = func(<-chan struct{}) <-chan struct{} { return s.gone }
	rt.Dial = func(ctx context.Context, _ remote.Options) (remote.Client, error) {
		if err := s.wait(ctx); err != nil {
			return nil, err
		}
		return &stalled{Client: mem, s: s}, nil
	}
	return s
}

// write notes a change outside .hoist/ and counts it like any call.
func (s *stall) write(ctx context.Context, p string) error {
	if !strings.Contains(p, "/.hoist/") {
		s.wrote.Store(true)
	}
	return s.wait(ctx)
}

// wait counts a call and, at the stalled one, blocks until ctx ends.
func (s *stall) wait(ctx context.Context) error {
	if s.calls.Add(1)-1 != s.at || s.wrote.Load() {
		return nil
	}
	s.hit.Store(true)
	s.once.Do(func() { close(s.gone) })
	select {
	case <-ctx.Done():
	case <-time.After(10 * time.Second):
		s.t.Error("the stalled call's context did not end")
	}
	return errClosed
}

type stalled struct {
	remote.Client
	s *stall
}

func (c *stalled) Unwrap() remote.Client { return c.Client }

func (c *stalled) List(ctx context.Context, dir string) ([]remote.Entry, error) {
	if err := c.s.wait(ctx); err != nil {
		return nil, err
	}
	return c.Client.List(ctx, dir)
}

func (c *stalled) Stat(ctx context.Context, p string) (remote.Entry, error) {
	if err := c.s.wait(ctx); err != nil {
		return remote.Entry{}, err
	}
	return c.Client.Stat(ctx, p)
}

func (c *stalled) Download(ctx context.Context, p string, w io.Writer, limit int64) error {
	if err := c.s.wait(ctx); err != nil {
		return err
	}
	return c.Client.Download(ctx, p, w, limit)
}

func (c *stalled) Upload(ctx context.Context, r io.Reader, p string) error {
	if err := c.s.write(ctx, p); err != nil {
		return err
	}
	return c.Client.Upload(ctx, r, p)
}

func (c *stalled) Rename(ctx context.Context, from, to string) error {
	if err := c.s.write(ctx, to); err != nil {
		return err
	}
	return c.Client.Rename(ctx, from, to)
}

func (c *stalled) Remove(ctx context.Context, p string) error {
	if err := c.s.write(ctx, p); err != nil {
		return err
	}
	return c.Client.Remove(ctx, p)
}

func (c *stalled) MkdirAll(ctx context.Context, dir string) error {
	if err := c.s.write(ctx, dir+"/"); err != nil {
		return err
	}
	return c.Client.MkdirAll(ctx, dir)
}

// runExit runs hoist as Execute does: the error is reported on stderr and
// turned into the process exit status; code is the status without the signal.
func runExit(t *testing.T, dir string, args ...string) (stdout, stderr string, status, code int) {
	t.Helper()
	var out, errb bytes.Buffer
	rt := *testRuntime(t)
	rt.Stdout, rt.Stderr, rt.Dir = &out, &errb, dir
	c, root := newCLI(&rt)
	root.SetArgs(args)
	if err := root.Execute(); err != nil {
		code = exitCodeOf(err)
		status = c.exit(err)
	}
	return out.String(), errb.String(), status, code
}

// checkAborted wants the abort of a hangup: 129 (130 for ctrl+c), the
// message, and no failure or offline fallback.
func checkAborted(t *testing.T, name, stdout, stderr string, status, code int) {
	t.Helper()
	human := stderr
	if strings.Contains(name, "--json") {
		// status reports no document when it fails, as before.
		if stdout != "" && !strings.Contains(stdout, `"exit_code": 130`) {
			t.Errorf("%s: report\n%s", name, stdout)
		}
	} else {
		human += stdout
	}
	if status != 129 || code != exitAbort || !strings.Contains(stderr, "Aborted;") ||
		strings.Contains(human, "falling back") || strings.Contains(human, "closed network connection") || strings.Contains(human, "context canceled") {
		t.Errorf("%s: status %d, code %d\n%s\n%s", name, status, code, stdout, stderr)
	}
}

// A hangup or ctrl+c while hoist connects aborts every command that
// connects: exit 129/130, "Aborted; nothing changed.", never offline mode.
func TestInterruptWhileConnecting(t *testing.T) {
	t.Parallel()
	staging := func(t *testing.T) string { return project(t, "staging") }
	pushed := func(t *testing.T) (string, *remotetest.Mem) {
		dir := staging(t)
		mem := fakeServer(t, atBase())
		if out, errOut, code := run(t, dir, "push", "--yes"); code != 0 {
			t.Fatalf("push %d\n%s\n%s", code, out, errOut)
		}
		return dir, mem
	}
	terminal := func(t *testing.T) {
		rt := testRuntime(t)
		rt.StdinTTY, rt.StdoutTTY = true, true
	}
	for _, c := range []struct {
		args  []string
		setup func(t *testing.T) string
	}{ // a leading "-" runs it without --plain (interactive)
		{[]string{"status"}, staging},
		{[]string{"status", "--json"}, staging},
		{[]string{"push", "--yes"}, staging},
		{[]string{"push", "--yes", "--json"}, staging},
		{[]string{"push", "--plan"}, staging},
		{[]string{"verify"}, staging},
		{[]string{"rollback", "--yes"}, func(t *testing.T) string { dir, _ := pushed(t); return dir }},
		{[]string{"backup"}, staging},
		{[]string{"restore", "--yes"}, func(t *testing.T) string {
			dir, _ := pushed(t)
			if out, errOut, code := run(t, dir, "backup"); code != 0 {
				t.Fatalf("backup %d\n%s\n%s", code, out, errOut)
			}
			return dir
		}},
		{[]string{"edit", ".htaccess"}, func(t *testing.T) string { editEnv(t, appendLine("x")); return staging(t) }},
		{[]string{"pull"}, staging},
		{[]string{"get", "index.php", "--yes"}, staging},
		{[]string{"-", "browse"}, func(t *testing.T) string { terminal(t); return staging(t) }},
		{[]string{"mark", "--yes"}, staging},
		{[]string{"unlock", "--yes"}, staging},
		{[]string{"clean", "--yes"}, staging},
		{[]string{"ls"}, staging},
		{[]string{"doctor"}, func(t *testing.T) string {
			dir := staging(t)
			write(t, dir, ".hoist/config.toml", strings.Replace(readFile(t, dir, ".hoist/config.toml"), "[targets.web]\n", "[targets.web]\nurl = \"https://shop.example.invalid/\"\n", 1))
			return dir
		}},
		{[]string{"task", "run", "warm", "--yes"}, func(t *testing.T) string { dir, _, _, _ := liveReleaseProject(t, taskConfig, nil); return dir }},
		{[]string{"docroot", "--yes"}, func(t *testing.T) string {
			dir, _, _, _ := liveReleaseProject(t, "docroot = \"~/public_html\"\n", map[string]string{"public_html/index.html": "old site"})
			return dir
		}},
		{[]string{"-", "init", "--protocol", "sftp", "--host", "deploy.example.invalid", "--user", "u", "--name", "web"}, func(t *testing.T) string {
			terminal(t)
			return t.TempDir()
		}},
	} {
		args := append([]string{"--plain"}, c.args...)
		if c.args[0] == "-" {
			args = c.args[1:]
		}
		name := strings.Join(args, " ")
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir := c.setup(t)
			s := interruptAt(t, 0, remotetest.NewMem(nil))
			stdout, stderr, status, code := runExit(t, dir, args...)
			if !s.hit.Load() {
				t.Fatalf("%s never connected: status %d\n%s\n%s", name, status, stdout, stderr)
			}
			checkAborted(t, name, stdout, stderr, status, code)
		})
	}
}

// After the login, a hangup while hoist takes the lock, reads the marker or
// inspects the files aborts too: each call up to the first change stalls once.
func TestInterruptWhilePlanning(t *testing.T) {
	t.Parallel()
	for _, args := range [][]string{{"status"}, {"verify"}, {"push", "--yes"}, {"push", "--plan"}, {"rollback", "--yes"}} {
		name := strings.Join(args, " ")
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			for n := 1; n < 50; n++ {
				ended := false
				t.Run(fmt.Sprint("call ", n), func(t *testing.T) {
					dir := project(t, "staging")
					mem := fakeServer(t, atBase())
					if args[0] == "rollback" {
						if out, errOut, code := run(t, dir, "push", "--yes"); code != 0 {
							t.Fatalf("push %d\n%s\n%s", code, out, errOut)
						}
					}
					s := interruptAt(t, n, mem)
					stdout, stderr, status, code := runExit(t, dir, append([]string{"--plain"}, args...)...)
					if ended = !s.hit.Load(); ended {
						return // the run ended before call n, or got past the plan
					}
					checkAborted(t, name, stdout, stderr, status, code)
				})
				if ended {
					return
				}
			}
			t.Error("the run never ended")
		})
	}
}

// Fetches that ctrl+c cut off are not answers: doctor aborts.
func TestInterruptWhileDoctorFetches(t *testing.T) {
	t.Parallel()
	dir := project(t, "staging")
	fakeServer(t, doctorServer())
	gone := make(chan struct{})
	var once sync.Once
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		once.Do(func() { close(gone) })
		<-r.Context().Done()
	}))
	t.Cleanup(srv.Close)
	rt := testRuntime(t)
	rt.HTTP = srv.Client()
	rt.TerminalGone = func(<-chan struct{}) <-chan struct{} { return gone }
	write(t, dir, ".hoist/config.toml", strings.Replace(readFile(t, dir, ".hoist/config.toml"), "[targets.web]\n", "[targets.web]\nurl = \""+srv.URL+"/\"\n", 1))
	stdout, stderr, status, code := runExit(t, dir, "--plain", "doctor")
	checkAborted(t, "doctor", stdout, stderr, status, code)
}
