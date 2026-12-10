package cmd

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strconv"

	"github.com/rasalas/hoist/internal/app"
	"github.com/rasalas/hoist/internal/config"
	"github.com/rasalas/hoist/internal/deploy"
	"github.com/rasalas/hoist/internal/remote"
	"github.com/rasalas/hoist/internal/secret"
	"github.com/rasalas/hoist/internal/term"
	"github.com/rasalas/hoist/internal/ui/prompt"
)

// session is a loaded config with one selected target.
type session struct {
	cli      *cli
	project  *config.Project
	target   *config.Target
	strategy deploy.Strategy // how runs reach the target; nil until a command needs it
}

func (c *cli) loadProject() (*config.Project, error) {
	explicit := c.flags.config
	if explicit != "" {
		explicit = c.absPath(explicit)
	}
	p, err := config.Load(c.rt.Dir, explicit)
	if errors.Is(err, config.ErrNotFound) {
		return nil, usagef("%v\n\nCreate one with `hoist init` (or `hoist init --from-vscode`), or pass --config", err)
	}
	if err != nil {
		return nil, usageErr(err)
	}
	return p, nil
}

// absPath resolves a local path argument against the working directory.
func (c *cli) absPath(p string) string {
	p = expandTilde(p)
	if filepath.IsAbs(p) {
		return filepath.Clean(p)
	}
	return filepath.Join(c.rt.Dir, p)
}

func (c *cli) loadSession() (*session, error) {
	p, err := c.loadProject()
	if err != nil {
		return nil, err
	}
	t, err := p.Target(c.flags.target)
	if err != nil {
		return nil, usageErr(err)
	}
	for _, w := range p.Warnings {
		term.Warn(w)
	}
	strategy, err := app.StrategyFor(t)
	if err != nil {
		return nil, usageErr(err)
	}
	return &session{cli: c, project: p, target: t, strategy: strategy}, nil
}

// envLabel is LIVE unless the target is marked staging or dev.
func envLabel(t *config.Target) string {
	if t.IsLive() {
		return "LIVE"
	}
	if t.Env == config.EnvDev {
		return "DEV"
	}
	return "STAGING"
}

func authLabel(t *config.Target) string {
	return secret.Describe(t.Password, t.PlainPassword)
}

// connector dials the target. Prompter, host key confirmation and warnings are
// pluggable so the TUI can show them as modals.
type connector struct {
	dialer    func(context.Context, remote.Options) (remote.Client, error)
	target    *config.Target
	prompter  secret.Prompter
	confirmHK func(remote.HostKeyQuestion) (bool, error)
	warn      func(string)
	info      func(string)
	trustNew  bool

	resolver *secret.Resolver
	saves    []func(context.Context) error
	sources  []string
	retried  bool
}

func (cl *cli) newConnector(t *config.Target, trustNew bool) *connector {
	c := &connector{dialer: cl.rt.Dial, target: t, warn: term.Warn, info: term.Info, trustNew: trustNew}
	if cl.ui.stdinTTY {
		c.prompter = prompt.Terminal{}
		c.confirmHK = prompt.Terminal{}.ConfirmHostKey
	}
	return c
}

func (c *connector) secretFunc(req secret.Request) remote.SecretFunc {
	return func() (string, error) {
		res, err := c.resolver.Resolve(context.Background(), req)
		if err != nil {
			return "", err
		}
		c.sources = append(c.sources, res.Source)
		if res.Save != nil {
			c.saves = append(c.saves, res.Save)
		}
		return res.Value, nil
	}
}

// AuthSource names where the password came from once connected.
func (c *connector) AuthSource() string {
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
		c.resolver = secret.NewResolver(c.prompter, c.warn)
	}
	id := t.Login() + ":" + strconv.Itoa(t.EffectivePort())
	pwKey := "password:" + id
	hk := remote.DefaultHostKeys()
	hk.TrustNew = c.trustNew
	hk.Confirm = c.confirmHK
	opts := remote.Options{
		Endpoint: t.Endpoint(),
		Password: c.secretFunc(secret.Request{
			Key: pwKey, Label: "Password for " + t.Protocol + "://" + id,
			Ref: t.Password, Plain: t.PlainPassword, StoreRef: config.DefaultKeychainRef(t),
		}),
		HostKeys: hk,
		Warn:     c.warn,
	}
	if t.PrivateKey != "" {
		opts.Passphrase = c.secretFunc(secret.Request{
			Key: "passphrase:" + t.PrivateKey, Label: "Passphrase for " + t.PrivateKey,
			Ref: t.Passphrase, Plain: t.PlainPassphrase, StoreRef: config.DefaultKeychainRef(t) + "#passphrase",
		})
	}
	used := len(c.sources)
	client, err := c.dialer(ctx, opts)
	var ae *remote.AuthError
	if err != nil && errors.As(err, &ae) && c.prompter != nil && !c.retried && len(c.sources) > used {
		c.retried = true
		c.saves = nil
		c.resolver.Reject(pwKey, "rejected the password from "+c.sources[len(c.sources)-1])
		c.sources = c.sources[:used]
		client, err = c.dialer(ctx, opts)
	}
	if err != nil {
		return nil, fmt.Errorf("connect to %s: %w", t.Host, err)
	}
	for _, save := range c.saves {
		if err := save(ctx); err != nil {
			c.warn("could not save to the Keychain: " + err.Error())
		} else {
			c.info("Saved the password to the macOS Keychain; hoist finds it there next time.")
		}
	}
	c.saves = nil
	return client, nil
}
