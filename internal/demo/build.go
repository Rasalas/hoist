package demo

import (
	"bytes"
	"context"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/rasalas/hoist/internal/app"
	"github.com/rasalas/hoist/internal/ui/presenter"
)

// builder prepares a scenario: the project's git history and the server
// state, deployed through hoist's own use cases so markers, manifests,
// releases and backups are real.
type builder struct {
	ctx   context.Context
	s     *Session
	srv   *Server
	dir   string    // the project
	clock time.Time // time of the next commit or deploy
	now   func() time.Time
	rt    *app.Runtime
	log   bytes.Buffer
}

func newBuilder(ctx context.Context, s *Session, rt *app.Runtime) *builder {
	b := &builder{ctx: ctx, s: s, dir: s.Project(), now: rt.Now, clock: rt.Now().Add(-72 * time.Hour).Truncate(time.Minute)}
	b.srv = newServer(s.Dir, pace{}, &taskSim{})
	setup := &app.Runtime{Stdout: &b.log, Stderr: &b.log, Dir: b.dir, LookupEnv: rt.LookupEnv, Version: rt.Version,
		Now: func() time.Time { return b.clock }, User: "alex", Host: "alex-laptop", PID: 4242}
	s.configure(setup, b.srv)
	b.rt = setup
	return b
}

// at moves the scenario's clock forward.
func (b *builder) at(d time.Duration) { b.clock = b.clock.Add(d) }

func (b *builder) write(name, content string) {
	p := filepath.Join(b.dir, filepath.FromSlash(name))
	must(os.MkdirAll(filepath.Dir(p), 0o755))
	must(os.WriteFile(p, []byte(content), 0o644))
}

func (b *builder) remove(names ...string) {
	for _, n := range names {
		must(os.RemoveAll(filepath.Join(b.dir, filepath.FromSlash(n))))
	}
}

func (b *builder) git(args ...string) {
	c := exec.CommandContext(b.ctx, "git", args...)
	c.Dir = b.dir
	date := b.clock.Format(time.RFC3339)
	c.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_CONFIG_NOSYSTEM=1",
		"GIT_AUTHOR_NAME=Alex Example", "GIT_AUTHOR_EMAIL=alex@example.invalid", "GIT_AUTHOR_DATE="+date,
		"GIT_COMMITTER_NAME=Alex Example", "GIT_COMMITTER_EMAIL=alex@example.invalid", "GIT_COMMITTER_DATE="+date)
	if out, err := c.CombinedOutput(); err != nil {
		panic(fmt.Errorf("git %s: %v\n%s", strings.Join(args, " "), err, out))
	}
}

func (b *builder) commit(msg string) {
	b.at(37 * time.Minute)
	b.git("add", "-A")
	b.git("commit", "-q", "--no-gpg-sign", "-m", msg)
}

// deploy runs a use case against the server as a staging target, so it
// needs no person; the scenario's config stays as it is.
func (b *builder) deploy(run func(a *app.App) error) {
	b.at(12 * time.Minute)
	local := filepath.Join(b.dir, ".hoist", "config.local.toml")
	must(os.WriteFile(local, []byte("[targets."+TargetName+"]\nenv = \"staging\"\n"), 0o644))
	defer os.Remove(local)
	out, _ := presenter.New(b.rt, presenter.Options{Plain: true})
	a := &app.App{RT: b.rt, Out: out, Ask: app.Nobody{}}
	if err := run(a); err != nil {
		panic(fmt.Errorf("scenario setup: %v\n%s", err, b.log.String()))
	}
}

func (b *builder) push(o app.PushOptions) {
	o.Yes = true
	b.deploy(func(a *app.App) error { return a.Push(b.ctx, o) })
}

// server writes a file on the server as someone else would.
func (b *builder) server(p, content string) {
	must(b.srv.Put(p, content))
	b.srv.touch(p, b.clock)
}

// upload copies what git tracks and vendor/ to the server by hand, without
// anything hoist would leave there.
func (b *builder) upload() {
	b.at(25 * time.Minute)
	must(filepath.WalkDir(b.dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if d.Name() == ".git" || d.Name() == ".hoist" {
				return filepath.SkipDir
			}
			return nil
		}
		rel, err := filepath.Rel(b.dir, p)
		if err != nil {
			return err
		}
		c, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		b.server("/var/www/acme-shop/"+filepath.ToSlash(rel), string(c))
		return nil
	}))
}

func must(err error) {
	if err != nil {
		panic(err)
	}
}
