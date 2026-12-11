package app

import (
	"context"
	"errors"
	"github.com/rasalas/hoist/internal/realpath"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/rasalas/hoist/internal/config"
	"github.com/rasalas/hoist/internal/deploy"
	"github.com/rasalas/hoist/internal/gitdiff"
	"github.com/rasalas/hoist/internal/meta"
	"github.com/rasalas/hoist/internal/remote"
	"github.com/rasalas/hoist/internal/secret"
)

// App runs the use cases of one invocation of hoist.
type App struct {
	RT  *Runtime
	Out Output
	Ask Interactor
	// TargetName and ConfigPath are the global -t and -c flags.
	TargetName string
	ConfigPath string
	// Interactive is true when a person answers on a styled terminal:
	// hoist init asks its questions, hoist browse runs.
	Interactive bool
	// Yes is set when --yes was given: hoist asks nothing beyond what it answers.
	Yes bool

	held *lockHold // the deploy lock this run holds
	// agentName is the PHP agent this run has on the server; doctor does not report it.
	agentName string
}

func (a *App) emit(e Event) { a.Out.Emit(e) }

// Session is a loaded config with one selected target.
type Session struct {
	Project  *config.Project
	Target   *config.Target
	Strategy deploy.Strategy
}

// LoadProject reads the config, searched upward from the working directory.
func (a *App) LoadProject() (*config.Project, error) {
	explicit := a.ConfigPath
	if explicit != "" {
		explicit = a.AbsPath(explicit)
	}
	p, err := config.Load(a.dir(), explicit)
	if errors.Is(err, config.ErrNotFound) {
		return nil, Usagef("%v\n\nCreate one with `hoist init` (or `hoist init --from-vscode`), or pass --config", err)
	}
	if err != nil {
		return nil, Usage(err)
	}
	return p, nil
}

// session selects name (or the -t target) in p and reports config warnings.
func (a *App) session(p *config.Project, name string) (*Session, error) {
	t, err := p.Target(name)
	if err != nil {
		return nil, Usage(err)
	}
	a.warnings(p)
	strategy, err := StrategyFor(t)
	if err != nil {
		return nil, Usage(err)
	}
	return &Session{Project: p, Target: t, Strategy: strategy}, nil
}

func (a *App) warnings(p *config.Project) {
	for _, w := range p.Warnings {
		a.emit(Warn{Text: w, Now: true})
	}
}

// LoadSession loads the config and the -t target.
func (a *App) LoadSession() (*Session, error) {
	p, err := a.LoadProject()
	if err != nil {
		return nil, err
	}
	return a.session(p, a.TargetName)
}

// AbsPath resolves a local path argument against the working directory.
func (a *App) AbsPath(p string) string {
	p = expandHome(p)
	if !filepath.IsAbs(p) {
		p = filepath.Join(a.dir(), p)
	}
	return realpath.Path(p)
}

// dir is the working directory with its links resolved, as git reports paths.
func (a *App) dir() string { return realpath.Dir(a.RT.Dir) }

// RelPath shows a path relative to the working directory when it lies below
// it, slash-separated on every OS.
func (a *App) RelPath(p string) string {
	for _, d := range []string{a.dir(), a.RT.Dir} {
		if r, err := filepath.Rel(d, p); err == nil && !strings.HasPrefix(r, "..") {
			return filepath.ToSlash(r)
		}
	}
	return p
}

func expandHome(p string) string {
	if p == "~" || strings.HasPrefix(p, "~/") {
		if home, err := os.UserHomeDir(); err == nil {
			return filepath.Join(home, strings.TrimPrefix(p, "~"))
		}
	}
	return p
}

// header starts a command's output with the project folder and target.
func (a *App) header(command string, s *Session, more ...string) {
	a.emit(Header{Command: command, Context: append([]string{filepath.Base(s.Project.Root), s.Target.Name}, more...)})
}

// EnvLabel is LIVE unless the target is marked staging or dev.
func EnvLabel(t *config.Target) string {
	if t.IsLive() {
		return "LIVE"
	}
	if t.Env == config.EnvDev {
		return "DEV"
	}
	return "STAGING"
}

func targetOf(s *Session) Target {
	t := s.Target
	return Target{Live: t.IsLive(), Env: EnvLabel(t), Name: t.Name, URL: t.URL(), Source: s.Project.Source}
}

func (a *App) targetCard(s *Session, status []Note) {
	a.emit(TargetCard{Target: targetOf(s), Status: status})
}

func authLabel(t *config.Target) string {
	return secret.Describe(t.Password, t.PlainPassword)
}

// conn is an open connection and how it was made.
type conn struct {
	remote.Client
	dialer *connector
}

// Unwrap lets remote.AsShell find the shell session.
func (c *conn) Unwrap() remote.Client { return c.Client }

// Home passes the login folder through (remote.Home looks for it).
func (c *conn) Home() string { return remote.Home(c.Client) }

// status is the target card's line for a connection: login and transport.
func (c *conn) status() []Note {
	auth := "signed in"
	if src := c.dialer.authSource(); src != "no password needed" {
		auth += " with " + src
	}
	parts := []Note{okNote(auth)}
	if c.Plaintext() {
		parts = append(parts, warnNote(c.Security()))
	} else {
		parts = append(parts, muted(c.Security()))
	}
	return parts
}

// connect dials with a Busy line. Warnings while connecting go to the target card.
func (a *App) connect(ctx context.Context, t *config.Target, trust bool) (*conn, error) {
	busy := "Connecting to " + t.URL()
	a.emit(Busy{Text: busy})
	d := a.newConnector(t, trust, false)
	stop := a.agentHint(d, busy)
	client, err := d.dial(ctx)
	stop()
	if name := d.certName; name != "" {
		client, err = a.offerTLSName(ctx, t, d, name, client, err)
	}
	if err != nil {
		a.emit(Idle{})
		return nil, err
	}
	// Reads retry after transient network errors; the engine reconnects for writes it can repeat.
	return &conn{Client: a.reconnecting(client, d), dialer: d}, nil
}

// reconnecting wraps a session of d so that reads retry (remote.Reconnecting).
func (a *App) reconnecting(c remote.Client, d *connector) remote.Client {
	rc := remote.Reconnecting(c, remote.DialFunc(d.dial))
	if a.RT.RetryDelays != nil {
		remote.SetRetryDelays(rc, a.RT.RetryDelays)
	}
	return rc
}

// agentHint says so in the live region when the SSH agent takes a while to
// sign the login, e.g. while it waits for Touch ID. Only the first login.
func (a *App) agentHint(d *connector, busy string) (stop func()) {
	wait := a.RT.AgentHint
	if wait == 0 {
		wait = 2 * time.Second
	}
	var mu sync.Mutex
	var timer *time.Timer
	shown, signing := false, false
	d.signing = func(on bool) {
		mu.Lock()
		defer mu.Unlock()
		if timer != nil {
			timer.Stop()
			timer = nil
		}
		signing = on
		if on {
			timer = time.AfterFunc(wait, func() {
				mu.Lock()
				defer mu.Unlock()
				if !signing {
					return
				}
				shown = true
				a.emit(Busy{Text: "Waiting for the SSH agent… approve the login if it asks (e.g. Touch ID)"})
			})
			return
		}
		if shown {
			shown = false
			a.emit(Busy{Text: busy})
		}
	}
	return func() {
		d.signing(false)
		d.signing = nil
	}
}

// markerNotes describe the deploy marker for the target card.
func markerNotes(m *meta.Marker, read bool) []Note {
	switch {
	case m != nil && len(m.Overlay) > 0:
		return []Note{warnNote("deployed " + gitdiff.Short(m.Commit) + " + " + overlaySummary(m.Overlay)), muted(MarkerSummary(m))}
	case m != nil:
		return []Note{muted("deployed "+gitdiff.Short(m.Commit), MarkerSummary(m))}
	case read:
		return []Note{muted("no deploy marker yet")}
	}
	return nil
}

// MarkerSummary is "2026-12-01 09:00 UTC by alex from main".
func MarkerSummary(m *meta.Marker) string {
	s := m.DeployedAt.UTC().Format("2006-01-02 15:04 UTC")
	if m.User != "" {
		s += " by " + m.User
	}
	if m.Branch != "" {
		s += " from " + m.Branch
	}
	if m.Uncommitted && len(m.Overlay) == 0 {
		s += ", with uncommitted edits"
	}
	switch m.Mark {
	case "verified":
		s += ", marked after a verify"
	case "forced":
		s += ", marked with --force (files did not match)"
	}
	return s
}

// connector dials the target, asking the Interactor for secrets.
type connector struct {
	rt       *Runtime
	dialer   func(context.Context, remote.Options) (remote.Client, error)
	target   *config.Target
	prompter Secrets
	warn     func(string)
	info     func(string)
	trustNew bool

	resolver *secret.Resolver
	saves    []func(context.Context) error
	sources  []string
	keys     []string // the request of each source
	retried  bool
	signing  func(bool) // reports agent signatures during the first login

	warnMu sync.Mutex
	warned map[string]bool // redials and extra connections repeat warnings
	// certName is a name the FTPS certificate is valid for, with a trusted
	// chain, when it does not match the host.
	certName string
}

// warnOnce passes each warning of the connection on once per run.
func (c *connector) warnOnce(m string) {
	c.warnMu.Lock()
	seen := c.warned[m]
	if c.warned == nil {
		c.warned = map[string]bool{}
	}
	c.warned[m] = true
	c.warnMu.Unlock()
	if !seen {
		c.warn(m)
	}
}

// newConnector reports warnings for the target card, or at once with now
// (commands without a card).
func (a *App) newConnector(t *config.Target, trustNew, now bool) *connector {
	return &connector{rt: a.RT, dialer: a.RT.Dial, target: t, trustNew: trustNew, prompter: a.Ask.Secrets(),
		warn: func(m string) { a.emit(Warn{Text: m, Now: now}) }, info: func(m string) { a.emit(Info{Text: m, Now: now}) }}
}

func (c *connector) secretFunc(req secret.Request) remote.SecretFunc {
	return func() (string, error) {
		res, err := c.resolver.Resolve(context.Background(), req)
		if err != nil {
			return "", err
		}
		c.sources = append(c.sources, res.Source)
		c.keys = append(c.keys, req.Key)
		if res.Save != nil {
			c.saves = append(c.saves, res.Save)
		}
		return res.Value, nil
	}
}

func (c *connector) authSource() string {
	if len(c.sources) == 0 {
		return "no password needed"
	}
	return c.sources[0]
}

// dial connects. When the server rejects a password and someone can be
// asked, it asks once more. Later calls reuse the secrets of the first.
func (c *connector) dial(ctx context.Context) (remote.Client, error) {
	t := c.target
	if c.resolver == nil {
		var p secret.Prompter
		if c.prompter != nil {
			p = c.prompter
		}
		c.resolver = c.rt.newResolver(p, c.warn)
	}
	id := t.Login() + ":" + strconv.Itoa(t.EffectivePort())
	pwKey := "password:" + id
	hk := remote.HostKeysFrom(c.rt.Env())
	hk.TrustNew = c.trustNew
	if c.prompter != nil {
		hk.Confirm = c.prompter.ConfirmHostKey
	}
	opts := remote.Options{
		Endpoint: t.Endpoint(),
		Password: c.secretFunc(secret.Request{
			Key: pwKey, Label: "Password for " + t.Protocol + "://" + id,
			Ref: t.Password, Plain: t.PlainPassword, StoreRef: config.DefaultKeychainRef(t),
		}),
		HostKeys:    hk,
		Warn:        c.warnOnce,
		CertName:    func(n string) { c.certName = n },
		SSHConfig:   c.sshConfig(),
		Getenv:      c.rt.Getenv,
		Timeout:     t.Timeout(),
		Agent:       t.Agent,
		Interactive: t.InteractiveAuth || len(t.PlainAnswers) > 0,
		Answers:     t.PlainAnswers,
	}
	if c.signing != nil {
		opts.AgentSigning = c.signing
	}
	if c.prompter != nil {
		opts.Prompt = func(host, q string, _ bool) (string, error) {
			label := host + " asks: " + strings.TrimSuffix(strings.TrimSpace(q), ":")
			v, _, err := c.prompter.PromptSecret(secret.Request{Key: "question:" + host, Label: label}, nil, false)
			return v, err
		}
	}
	if t.PrivateKey != "" {
		opts.Passphrase = c.secretFunc(secret.Request{
			Key: "passphrase:" + t.PrivateKey, Label: "Passphrase for " + t.PrivateKey,
			Ref: t.Passphrase, Plain: t.PlainPassphrase, StoreRef: config.DefaultKeychainRef(t) + "#passphrase",
		})
	}
	for _, j := range t.Jumps {
		id := j.Login()
		rj := remote.Jump{Host: j.Host, Port: j.Port, User: j.User, PrivateKey: j.PrivateKey, Agent: j.Agent,
			Interactive: j.InteractiveAuth || len(j.PlainAnswers) > 0, Answers: j.PlainAnswers}
		rj.Password = c.secretFunc(secret.Request{
			Key: "password:jump:" + id, Label: "Password for jump host ssh://" + id,
			Ref: j.Password, Plain: j.PlainPassword, StoreRef: config.JumpKeychainRef(j),
		})
		if j.PrivateKey != "" {
			rj.Passphrase = c.secretFunc(secret.Request{
				Key: "passphrase:" + j.PrivateKey, Label: "Passphrase for " + j.PrivateKey,
				Ref: j.Passphrase, Plain: j.PlainPassphrase, StoreRef: config.JumpKeychainRef(j) + "#passphrase",
			})
		}
		opts.Jumps = append(opts.Jumps, rj)
	}
	used := len(c.sources)
	client, err := c.dialer(ctx, opts)
	var ae *remote.AuthError
	if err != nil && errors.As(err, &ae) && c.prompter != nil && !c.retried && len(c.sources) > used {
		// The secret asked last is the one the server rejected: logins run in order.
		c.retried = true
		c.saves = nil
		c.resolver.Reject(c.keys[len(c.keys)-1], "rejected the password from "+c.sources[len(c.sources)-1])
		c.sources, c.keys = c.sources[:used], c.keys[:used]
		client, err = c.dialer(ctx, opts)
	}
	if err != nil {
		return nil, &connectError{host: t.Host, err: remote.Interrupted(ctx, err)}
	}
	for _, save := range c.saves {
		if err := save(ctx); err != nil {
			c.warn("could not save to the " + secret.StoreName() + ": " + err.Error())
		} else {
			c.info("Saved the password to the " + secret.StoreName() + "; hoist finds it there next time.")
		}
	}
	c.saves = nil
	return client, nil
}

// sshConfig is the target's ssh_config, unless HOIST_SSH_CONFIG names one.
func (c *connector) sshConfig() string {
	if c.target.SSHConfig != "" && c.rt.Getenv("HOIST_SSH_CONFIG") == "" {
		return expandHome(c.target.SSHConfig)
	}
	return c.rt.sshConfig()
}

// plural picks the singular or plural form; with one form it appends "s".
func plural(n int, forms ...string) string {
	if n == 1 {
		return forms[0]
	}
	if len(forms) > 1 {
		return forms[1]
	}
	return forms[0] + "s"
}
