package app

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/rasalas/hoist/internal/agent"
	"github.com/rasalas/hoist/internal/config"
	"github.com/rasalas/hoist/internal/deploy"
	"github.com/rasalas/hoist/internal/meta"
	"github.com/rasalas/hoist/internal/remote"
	"github.com/rasalas/hoist/internal/task"
)

// phpAgent is the temporary PHP agent of one run (ADR 052): uploaded after
// the confirmation, probed, used by the run's tasks and removed on every path.
type phpAgent struct {
	a       *App
	s       *Session
	c       remote.Client
	actions []agent.Action
	index   map[string]int // hook and task name to action
	client  *agent.Client
	remove  func(context.Context) error
	stopKA  func()
}

func agentKey(s task.Spec) string { return s.Hook + "\x00" + s.Name }

// newPHPAgent returns the agent for the tasks among specs that need one;
// nil when none does.
func (a *App) newPHPAgent(s *Session, c remote.Client, specs []task.Spec) *phpAgent {
	p := &phpAgent{a: a, s: s, c: c, index: map[string]int{}}
	for _, sp := range specs {
		var ac agent.Action
		switch {
		case sp.Artisan != "":
			argv, _ := config.SplitArgs(sp.Artisan) // validated with the config
			ac = agent.Action{Name: sp.Name, Kind: agent.KindArtisan, Argv: argv, Symlink: sp.Name == "laravel:storage:link"}
		case sp.PHP != "":
			ac = agent.Action{Name: sp.Name, Kind: agent.KindPHP, File: sp.PHP}
		case sp.Builtin && sp.Name == "opcache:reset" && sp.Command == "":
			ac = agent.Action{Name: sp.Name, Kind: agent.KindOpcache}
		default:
			continue
		}
		p.index[agentKey(sp)] = len(p.actions)
		p.actions = append(p.actions, ac)
	}
	if len(p.actions) == 0 {
		return nil
	}
	return p
}

// setup is the agent's place in the gate's run.
func (p *phpAgent) setup() *deploy.Setup {
	if p == nil {
		return nil
	}
	return &deploy.Setup{Start: p.start, Stop: p.stop}
}

// depth counts the folders of a relative path.
func depth(rel string) int {
	rel = strings.Trim(rel, "/")
	if rel == "" {
		return 0
	}
	return strings.Count(rel, "/") + 1
}

// start uploads the agent and probes it; any failure ends the run before a task.
func (p *phpAgent) start(ctx context.Context) error {
	t := p.s.Target
	base, err := url.Parse(t.SiteURL)
	if err != nil || base.Host == "" {
		return fmt.Errorf("tasks on %s need url to reach the web root: %q is not a URL", t.Name, t.SiteURL)
	}
	if p.a.held == nil {
		return errors.New("the PHP agent needs the deploy lock")
	}
	// PHP resolves links in its own path: on release targets the script sits
	// in releases/<id>/, two folders below the remote root.
	up := depth(t.PublicDir)
	upMeta := up
	if t.IsReleases() {
		upMeta += 2
	}
	// With public_dir, .hoist/ lies outside the web root: the key goes there.
	s, err := agent.New(p.actions, p.a.held.lock.Token, upMeta, up, t.PublicDir != "")
	if err != nil {
		return err
	}
	p.stopKA = p.a.held.keepAlive()
	p.a.agentName = s.Name()
	p.remove, err = deploy.UploadAgent(ctx, p.c, t.WebRoot(), t.MetaRoot(), s)
	if err != nil {
		return err
	}
	store := meta.Store{C: p.c, Root: t.MetaRoot()}
	wait := p.a.RT.AgentWait
	if wait <= 0 {
		wait = time.Minute
	}
	p.client = &agent.Client{HTTP: p.a.RT.agentHTTP(), URL: siteURL(base, s.Name()), Script: s, Grace: wait, Poll: min(2*time.Second, wait/10),
		ReadStatus: func(ctx context.Context) ([]byte, error) { return store.ReadAgentStatus(ctx, s.ID) }}
	where := fmt.Sprintf("url = %q must serve %s", base.Redacted(), t.WebRoot())
	if t.PublicDir != "" {
		where += fmt.Sprintf(" (public_dir = %q)", t.PublicDir)
	}
	if _, err := p.client.Probe(ctx); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return fmt.Errorf("the PHP agent did not run: %v; %s, and PHP must run there", err, where)
	}
	// The probe wrote its sequence number into .hoist/: PHP and this
	// connection must see the same folder, or the status file cannot help.
	if _, err := p.c.Stat(ctx, meta.AgentFile(t.MetaRoot(), s.ID, meta.AgentSeq)); err != nil {
		return fmt.Errorf("the PHP agent ran, but its files are not in %s/%s: %s, the folder the run uploads to", t.MetaRoot(), meta.Dir, where)
	}
	return nil
}

// stop asks the agent to remove itself and removes what is left.
func (p *phpAgent) stop(ctx context.Context) error {
	if p.stopKA != nil {
		p.stopKA()
	}
	defer func() { p.a.agentName = "" }()
	if p.client != nil {
		_ = p.client.Shutdown(ctx) // best effort: the files are removed below either way
	}
	if p.remove == nil {
		return nil
	}
	return p.remove(ctx)
}

// Run runs a php or artisan task (task.PHPAgent).
func (p *phpAgent) Run(ctx context.Context, s task.Spec, out io.Writer) (int, error) {
	i, ok := p.index[agentKey(s)]
	if !ok || p.client == nil {
		return -1, fmt.Errorf("task %s is not one of the PHP agent's", s.Name)
	}
	d, err := p.client.Run(ctx, i, s.Env, out)
	switch {
	case err != nil:
		return -1, err
	case d.Code != 0 && d.Error != "":
		return d.Code, errors.New(d.Error)
	}
	return d.Code, nil
}

// opcache resets OPcache through the agent (ADR 042, 052).
func (p *phpAgent) opcache(ctx context.Context, s task.Spec, line func(string)) error {
	i, ok := p.index[agentKey(s)]
	if !ok || p.client == nil {
		return errors.New("opcache:reset is not one of the PHP agent's actions")
	}
	d, err := p.client.Run(ctx, i, nil, nil)
	if err != nil {
		return err
	}
	if d.Code != 0 {
		return errors.New(d.Error)
	}
	switch d.Opcache {
	case "ok":
		line("OPcache reset through " + p.s.Target.SiteURL)
		return nil
	case "off", "missing":
		line("OPcache is not enabled for the web server; nothing to reset")
		return nil
	case "denied":
		if p.s.Target.AgentTasks() {
			return errors.New("opcache_reset() was refused (opcache.restrict_api?)")
		}
		return errors.New("opcache_reset() was refused (opcache.restrict_api?); set opcache_reset to a command that resets PHP-FPM")
	}
	return fmt.Errorf("the PHP agent answered %q", d.Opcache)
}

// agentHTTP is the agent's client: no redirects, and no overall timeout,
// since a task runs as long as its own timeout allows.
func (rt *Runtime) agentHTTP() *http.Client {
	c := rt.httpClient()
	c.Timeout = 0
	return c
}

// needsAgent reports whether a task among specs runs through the PHP agent.
func needsAgent(specs ...[]task.Spec) bool {
	for _, ss := range specs {
		for _, s := range ss {
			if s.Agent() || (s.Builtin && s.Name == "opcache:reset" && s.Command == "") {
				return true
			}
		}
	}
	return false
}

// agentNotes tell the plan card and the review that a PHP script runs on the server.
func agentNotes(t *config.Target) []Note {
	n := []Note{warnNote("runs a temporary PHP script on the server: " + meta.AgentScript(t.WebRoot(), "…") +
		", requested through " + t.SiteURL + " and removed afterwards")}
	if strings.HasPrefix(t.SiteURL, "http://") {
		n = append(n, warnNote("url uses plain http: the agent's requests are signed, but anyone on the way can read them and the task output"))
	}
	return n
}
