package remote

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/agent"
)

// dialSSH logs in to the endpoint, through its jump hosts, and returns
// one connection that can carry SFTP and exec sessions.
func dialSSH(ctx context.Context, o Options) (*ssh.Client, error) {
	cfg := loadSSHConfig(o.SSHConfig, o.getenv, o.Warn)
	t := o.Endpoint
	h, err := cfg.resolve(t.Host, t.Port, t.User)
	if err != nil {
		return nil, err
	}
	cfg.setAgent(&h, o.Agent)
	target := credentials{password: o.Password, interactive: o.Interactive, answers: o.Answers}
	if t.PrivateKey != "" {
		if target.key, err = loadKey(t.PrivateKey, o.Passphrase); err != nil {
			return nil, err
		}
	}
	chain, err := o.jumpChain(cfg, h)
	if err != nil {
		return nil, err
	}
	var hops []*ssh.Client
	closeHops := func() {
		for i := len(hops) - 1; i >= 0; i-- {
			_ = hops[i].Close()
		}
	}
	var via *ssh.Client
	for _, j := range chain {
		if len(j.host.knownHosts) == 0 {
			j.host.knownHosts = h.knownHosts
		}
		c, err := o.login(ctx, via, j.host, j.cred)
		if err != nil {
			closeHops()
			return nil, fmt.Errorf("jump host %s: %w", j.host.alias, err)
		}
		hops = append(hops, c)
		via = c
	}
	c, err := o.login(ctx, via, h, target)
	if err != nil {
		closeHops()
		return nil, err
	}
	if len(hops) > 0 {
		go func() {
			_ = c.Wait()
			closeHops()
		}()
	}
	if h.aliveInterval > 0 {
		go keepAlive(c, h.aliveInterval, h.aliveCountMax)
	}
	return c, nil
}

// credentials are what one login offers besides the ssh config.
type credentials struct {
	key         ssh.Signer
	password    SecretFunc
	interactive bool
	answers     []string
}

type jumpHost struct {
	host sshHost
	cred credentials
}

// jumpChain resolves Options.Jumps, or else the ProxyJump of the target.
func (o Options) jumpChain(cfg *sshConfig, target sshHost) ([]jumpHost, error) {
	var out []jumpHost
	if len(o.Jumps) == 0 {
		for _, spec := range target.jumps {
			jh, err := cfg.jump(spec)
			if err != nil {
				return nil, err
			}
			out = append(out, jumpHost{host: jh})
		}
		return out, nil
	}
	for _, j := range o.Jumps {
		jh, err := cfg.resolve(j.Host, j.Port, j.User)
		if err != nil {
			return nil, fmt.Errorf("jump host %s: %w", j.Host, err)
		}
		jh.jumps = nil
		cfg.setAgent(&jh, j.Agent)
		c := credentials{password: j.Password, interactive: j.Interactive, answers: j.Answers}
		if j.PrivateKey != "" {
			if c.key, err = loadKey(j.PrivateKey, j.Passphrase); err != nil {
				return nil, fmt.Errorf("jump host %s: %w", j.Host, err)
			}
		}
		out = append(out, jumpHost{host: jh, cred: c})
	}
	return out, nil
}

func (o Options) getenv(k string) string {
	if o.Getenv == nil {
		return ""
	}
	return o.Getenv(k)
}

// login opens one SSH connection to h, directly or through via. Public keys
// go first (key, then the agent, then identity files), the password last.
func (o Options) login(ctx context.Context, via *ssh.Client, h sshHost, cred credentials) (*ssh.Client, error) {
	addr := h.addr()
	keys := &signers{host: h, key: cred.key, signing: o.AgentSigning}
	defer keys.close()
	auths := []ssh.AuthMethod{ssh.PublicKeysCallback(keys.get)}
	dl := &deadline{}
	if cred.password != nil || cred.interactive {
		auths = append(auths, o.passwordAuths(h, cred, &keys.asked, dl)...)
	}

	hk := o.HostKeys
	if hk == nil {
		hk = &HostKeys{}
	}
	if len(h.knownHosts) > 0 && len(hk.Files) > 0 {
		c := *hk
		c.Files = h.knownHosts
		hk = &c
	}
	cb, algos, err := hk.Callback(addr)
	if err != nil {
		return nil, err
	}
	cfg := &ssh.ClientConfig{User: h.user, Auth: auths, HostKeyCallback: cb, HostKeyAlgorithms: algos}

	var conn net.Conn
	if via == nil {
		dctx, cancel := context.WithTimeout(ctx, o.Timeout)
		conn, err = o.NetDial(dctx, "tcp", addr)
		cancel()
	} else {
		dctx, cancel := context.WithTimeout(ctx, o.Timeout)
		conn, err = via.DialContext(dctx, "tcp", addr)
		cancel()
	}
	if err != nil {
		return nil, err
	}
	if err := keys.openAgent(ctx, o.Timeout); err != nil && h.agentSet {
		o.Warn(err.Error())
	}

	// An agent may wait for a touch or an approval before it signs.
	limit := o.Timeout
	if keys.agent != nil && o.AuthTimeout > limit {
		limit = o.AuthTimeout
	}
	timer := time.AfterFunc(limit, func() { _ = conn.Close() })
	dl.start(timer, limit)
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	sc, chans, reqs, err := ssh.NewClientConn(conn, addr, cfg)
	expired, cancelled := !dl.stop(), !stop()
	if err != nil {
		_ = conn.Close()
		switch {
		case cancelled && ctx.Err() != nil:
			return nil, ctx.Err()
		case expired:
			return nil, fmt.Errorf("ssh login to %s took longer than %s", addr, limit)
		case strings.Contains(strings.ToLower(err.Error()), "too many authentication failures"):
			return nil, &AuthError{Err: keys.agentHint(err, true)}
		case strings.Contains(err.Error(), "unable to authenticate"):
			return nil, &AuthError{Err: keys.agentHint(keys.explain(err), false)}
		}
		return nil, err
	}
	return ssh.NewClient(sc, chans, reqs), nil
}

// deadline is the login timer; it holds while a person answers a prompt.
type deadline struct {
	mu    sync.Mutex
	t     *time.Timer
	limit time.Duration
}

func (d *deadline) start(t *time.Timer, limit time.Duration) {
	d.mu.Lock()
	d.t, d.limit = t, limit
	d.mu.Unlock()
}

// hold stops the timer until the returned func runs.
func (d *deadline) hold() (resume func()) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.t == nil || !d.t.Stop() {
		return func() {}
	}
	return func() {
		d.mu.Lock()
		defer d.mu.Unlock()
		if d.t != nil {
			d.t.Reset(d.limit)
		}
	}
}

// stop ends the timer; false when it fired.
func (d *deadline) stop() bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	t := d.t
	d.t = nil
	return t.Stop()
}

// passwordAuths asks for the password only if the server gets that far;
// asked records that it did. With interactive set, other keyboard-interactive
// questions take the predefined answers first, then go to Options.Prompt.
func (o Options) passwordAuths(h sshHost, cred credentials, asked *bool, dl *deadline) []ssh.AuthMethod {
	var once sync.Once
	var pw string
	var pwErr error
	get := func() (string, error) {
		once.Do(func() {
			*asked = true
			defer dl.hold()()
			pw, pwErr = cred.password()
		})
		return pw, pwErr
	}
	var out []ssh.AuthMethod
	if cred.password != nil {
		out = append(out, ssh.PasswordCallback(get))
	}
	answers := append([]string(nil), cred.answers...)
	out = append(out, ssh.KeyboardInteractive(func(_, _ string, questions []string, echos []bool) ([]string, error) {
		replies := make([]string, len(questions))
		for i, q := range questions {
			isPassword := !echos[i] && strings.Contains(strings.ToLower(q), "password")
			switch {
			case cred.interactive && len(answers) > 0:
				replies[i], answers = answers[0], answers[1:]
			case isPassword && cred.password != nil:
				p, err := get()
				if err != nil {
					return nil, err
				}
				replies[i] = p
			case !cred.interactive:
				return nil, fmt.Errorf("unsupported keyboard-interactive prompt %q (interactive_auth = true lets hoist ask you)", q)
			case o.Prompt == nil:
				return nil, fmt.Errorf("%s asks %q (keyboard-interactive) and nobody can answer it here; run hoist in a terminal", h.alias, strings.TrimSpace(q))
			default:
				resume := dl.hold()
				a, err := o.Prompt(h.alias, q, echos[i])
				resume()
				if err != nil {
					return nil, err
				}
				replies[i] = a
			}
		}
		return replies, nil
	}))
	return out
}

// signers collects the public keys one login offers.
type signers struct {
	host      sshHost
	key       ssh.Signer // private_key from the target
	agent     agent.ExtendedAgent
	agentConn net.Conn
	skipped   []string // encrypted identity files hoist could not use
	agentKeys int      // keys the agent offered in the last attempt
	signing   func(bool)
	asked     bool // the server got as far as the password
}

func (s *signers) openAgent(ctx context.Context, timeout time.Duration) error {
	if s.host.agent == "" {
		return nil
	}
	d := net.Dialer{Timeout: timeout}
	conn, err := d.DialContext(ctx, "unix", s.host.agent)
	if err != nil {
		return fmt.Errorf("ssh-agent at %s: %v", s.host.agent, err)
	}
	s.agentConn, s.agent = conn, agent.NewClient(conn)
	return nil
}

func (s *signers) close() {
	if s.agentConn != nil {
		_ = s.agentConn.Close()
	}
}

func (s *signers) get() ([]ssh.Signer, error) {
	var out []ssh.Signer
	seen := map[string]bool{}
	add := func(k ssh.Signer) {
		id := string(k.PublicKey().Marshal())
		if !seen[id] {
			seen[id] = true
			out = append(out, k)
		}
	}
	if s.key != nil {
		add(s.key)
	}
	s.agentKeys = 0
	if s.agent != nil {
		ks, err := s.agent.Signers()
		if err == nil {
			var allowed map[string]bool
			if s.host.identitiesOnly {
				allowed = s.identityPublicKeys()
			}
			for _, k := range ks {
				if allowed == nil || allowed[string(k.PublicKey().Marshal())] {
					if !seen[string(k.PublicKey().Marshal())] {
						s.agentKeys++
					}
					add(watchSigning(k, s.signing))
				}
			}
		}
	}
	for _, f := range s.host.identityFiles {
		data, err := os.ReadFile(f)
		if err != nil {
			continue
		}
		k, err := ssh.ParsePrivateKey(data)
		var missing *ssh.PassphraseMissingError
		if errors.As(err, &missing) {
			if !seen[string(missing.PublicKey.Marshal())] {
				s.skipped = append(s.skipped, f)
			}
			continue
		}
		if err == nil {
			add(k)
		}
	}
	return out, nil
}

// identityPublicKeys are the keys IdentitiesOnly lets the agent offer.
func (s *signers) identityPublicKeys() map[string]bool {
	out := map[string]bool{}
	if s.key != nil {
		out[string(s.key.PublicKey().Marshal())] = true
	}
	for _, f := range s.host.identityFiles {
		if pub, err := os.ReadFile(f + ".pub"); err == nil {
			if k, _, _, _, err := ssh.ParseAuthorizedKey(pub); err == nil {
				out[string(k.Marshal())] = true
				continue
			}
		}
		data, err := os.ReadFile(f)
		if err != nil {
			continue
		}
		k, err := ssh.ParsePrivateKey(data)
		var missing *ssh.PassphraseMissingError
		switch {
		case err == nil:
			out[string(k.PublicKey().Marshal())] = true
		case errors.As(err, &missing) && missing.PublicKey != nil:
			out[string(missing.PublicKey.Marshal())] = true
		}
	}
	return out
}

func (s *signers) explain(err error) error {
	if len(s.skipped) == 0 {
		return err
	}
	return fmt.Errorf("%w (skipped encrypted keys %s; add them to ssh-agent)", err, strings.Join(s.skipped, ", "))
}

// agentHint points at ~/.ssh/config when agent keys may have used up the
// server's attempts (MaxAuthTries) before the right key or the password.
// A rejected password is just a wrong password.
func (s *signers) agentHint(err error, tooMany bool) error {
	if !tooMany && (s.agentKeys == 0 || s.asked) {
		return err
	}
	what := "too many keys were offered"
	if s.agentKeys > 0 {
		what = fmt.Sprintf("ssh-agent offered %d %s first", s.agentKeys, map[bool]string{true: "key", false: "keys"}[s.agentKeys == 1])
	}
	return fmt.Errorf("%w (%s; set \"IdentitiesOnly yes\" with an IdentityFile, or \"IdentityAgent none\", under \"Host %s\" in ~/.ssh/config)", err, what, s.host.alias)
}

// keepAlive closes c after count unanswered keepalives, so a dead
// connection fails fast instead of hanging.
func keepAlive(c *ssh.Client, every time.Duration, count int) {
	done := make(chan struct{})
	go func() {
		_ = c.Wait()
		close(done)
	}()
	t := time.NewTicker(every)
	defer t.Stop()
	missed := 0
	for {
		select {
		case <-done:
			return
		case <-t.C:
		}
		reply := make(chan error, 1)
		go func() {
			_, _, err := c.SendRequest("keepalive@openssh.com", true, nil)
			reply <- err
		}()
		select {
		case err := <-reply:
			if err != nil {
				return
			}
			missed = 0
		case <-time.After(every):
			if missed++; missed >= count {
				_ = c.Close()
				return
			}
		case <-done:
			return
		}
	}
}

// shellProbe is what a server with a shell prints for probeShell.
const shellProbe = "hoist-shell-ok"

// probeShell checks that the server runs commands; an SFTP-only account
// (ForceCommand internal-sftp) does not.
func probeShell(ctx context.Context, c *ssh.Client, timeout time.Duration) error {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	var out bytes.Buffer
	code, err := runSession(ctx, c, "echo "+shellProbe, ExecOptions{Stdout: &out})
	if err != nil || code != 0 || strings.TrimSpace(out.String()) != shellProbe {
		return errNoShell
	}
	return nil
}

var errNoShell = errors.New(`the server accepts SFTP but runs no commands (no shell access); use protocol = "sftp" for this target`)

// watchSigning reports the signatures of an agent key to on.
func watchSigning(k ssh.Signer, on func(bool)) ssh.Signer {
	if on == nil {
		return k
	}
	as, ok := k.(ssh.AlgorithmSigner)
	if !ok {
		return k
	}
	w := watchedSigner{as, on}
	if m, ok := k.(ssh.MultiAlgorithmSigner); ok {
		return watchedMultiSigner{w, m.Algorithms}
	}
	return w
}

type watchedSigner struct {
	ssh.AlgorithmSigner
	on func(bool)
}

func (w watchedSigner) Sign(r io.Reader, data []byte) (*ssh.Signature, error) {
	w.on(true)
	defer w.on(false)
	return w.AlgorithmSigner.Sign(r, data)
}

func (w watchedSigner) SignWithAlgorithm(r io.Reader, data []byte, algo string) (*ssh.Signature, error) {
	w.on(true)
	defer w.on(false)
	return w.AlgorithmSigner.SignWithAlgorithm(r, data, algo)
}

type watchedMultiSigner struct {
	watchedSigner
	algos func() []string
}

func (w watchedMultiSigner) Algorithms() []string { return w.algos() }
