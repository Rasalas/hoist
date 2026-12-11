package remote

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"
)

// sshOptions dial s as hoist with a scratch known_hosts, no ssh_config and an empty environment.
func sshOptions(t *testing.T, s *testSSH, env map[string]string) Options {
	t.Helper()
	return Options{
		Endpoint: Endpoint{Protocol: SSH, Host: "127.0.0.1", Port: s.Port, User: "hoist"},
		Password: func() (string, error) { return "pw", nil },
		HostKeys: &HostKeys{SaveTo: filepath.Join(t.TempDir(), "known_hosts"), TrustNew: true},
		Getenv:   func(k string) string { return env[k] },
		Timeout:  5 * time.Second,
	}
}

func dialT(t *testing.T, o Options) Client {
	t.Helper()
	c, err := Dial(context.Background(), o)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	return c
}

func noPassword(t *testing.T) SecretFunc {
	return func() (string, error) {
		t.Error("asked for the password")
		return "", errors.New("no password")
	}
}

func TestSSHExecStreamsOutputAndExitCodes(t *testing.T) {
	s := newTestSSH(t, nil)
	s.needShell(t)
	c := dialT(t, sshOptions(t, s, nil))
	sh, ok := AsShell(c)
	if !ok || c.Security() != "SSH" {
		t.Fatalf("not a shell client: %T %s", c, c.Security())
	}
	if err := os.Mkdir(filepath.Join(s.Dir, "sub dir"), 0o755); err != nil {
		t.Fatal(err)
	}
	var out, errOut bytes.Buffer
	code, err := sh.Exec(context.Background(), `pwd; echo "$GREETING"; cat; echo oops >&2; exit 3`, ExecOptions{
		Dir: "sub dir", Env: map[string]string{"GREETING": "it's me"}, Stdin: strings.NewReader("from stdin\n"), Stdout: &out, Stderr: &errOut})
	if err != nil || code != 3 {
		t.Fatalf("code %d err %v", code, err)
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 3 || !strings.HasSuffix(lines[0], "/sub dir") || lines[1] != "it's me" || lines[2] != "from stdin" || errOut.String() != "oops\n" {
		t.Errorf("stdout %q stderr %q", out.String(), errOut.String())
	}
	if code, err := sh.Exec(context.Background(), "true", ExecOptions{}); code != 0 || err != nil {
		t.Errorf("true: %d %v", code, err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	if _, err := sh.Exec(ctx, "sleep 5", ExecOptions{}); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("cancelled exec: %v", err)
	}
}

func TestSSHSymlinkReadLinkAndPosixRename(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the in-test SFTP server keeps links as Windows paths and needs the symlink privilege; hoist's servers are POSIX")
	}
	s := newTestSSH(t, nil)
	c := dialT(t, sshOptions(t, s, nil))
	sh, _ := AsShell(c)
	ctx := context.Background()
	for _, d := range []string{"releases/a", "releases/b"} {
		if err := c.MkdirAll(ctx, d); err != nil {
			t.Fatal(err)
		}
		if err := c.Upload(ctx, strings.NewReader(d), d+"/index.php"); err != nil {
			t.Fatal(err)
		}
	}
	if err := sh.Symlink(ctx, "releases/a", "current"); err != nil {
		t.Fatal(err)
	}
	if got, err := sh.ReadLink(ctx, "current"); err != nil || got != "releases/a" {
		t.Fatalf("readlink %q %v", got, err)
	}
	if err := sh.Symlink(ctx, "releases/b", ".current.tmp"); err != nil {
		t.Fatal(err)
	}
	if err := sh.PosixRename(ctx, ".current.tmp", "current"); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.Readlink(filepath.Join(s.Dir, "current")); got != "releases/b" {
		t.Errorf("current -> %q", got)
	}
	var buf bytes.Buffer
	if err := c.Download(ctx, "current/index.php", &buf, 0); err != nil || buf.String() != "releases/b" {
		t.Errorf("through the link: %q %v", buf.String(), err)
	}
	if _, err := sh.ReadLink(ctx, "missing"); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("missing link: %v", err)
	}
}

func TestSSHThroughReconnecting(t *testing.T) {
	s := newTestSSH(t, nil)
	o := sshOptions(t, s, nil)
	c := Reconnecting(dialT(t, o), DialFunc(func(ctx context.Context) (Client, error) { return Dial(ctx, o) }))
	sh, ok := AsShell(c)
	if !ok {
		t.Fatal("Reconnecting hides the shell")
	}
	var out bytes.Buffer
	if code, err := sh.Exec(context.Background(), "echo hi", ExecOptions{Stdout: &out}); code != 0 || err != nil || out.String() != "hi\n" {
		t.Errorf("%d %v %q", code, err, out.String())
	}
	if err := c.(Redialer).Reconnect(context.Background()); err != nil {
		t.Fatal(err)
	}
	if code, err := sh.Exec(context.Background(), "true", ExecOptions{}); code != 0 || err != nil {
		t.Errorf("after reconnect: %d %v", code, err)
	}
	so := sshOptions(t, s, nil)
	so.Endpoint.Protocol = SFTP
	if _, ok := AsShell(Reconnecting(dialT(t, so), nil)); ok {
		t.Error("an sftp session must not count as a shell")
	}
}

func TestSSHWithoutShellSaysUseSFTP(t *testing.T) {
	s := newTestSSH(t, func(s *testSSH) { s.NoShell = true })
	_, err := Dial(context.Background(), sshOptions(t, s, nil))
	if err == nil || !strings.Contains(err.Error(), `protocol = "sftp"`) {
		t.Fatalf("err %v", err)
	}
	o := sshOptions(t, s, nil)
	o.Endpoint.Protocol = SFTP
	dialT(t, o)
}

func TestSSHAgentLogin(t *testing.T) {
	priv, pub := newEd25519(t)
	s := newTestSSH(t, func(s *testSSH) { s.Authorized = []ssh.PublicKey{pub}; s.Password = "" })
	sock := startAgent(t, priv)
	o := sshOptions(t, s, map[string]string{"SSH_AUTH_SOCK": sock})
	o.Password = noPassword(t)
	var signing []bool
	o.AgentSigning = func(on bool) { signing = append(signing, on) }
	dialT(t, o)
	if len(signing) != 2 || !signing[0] || signing[1] {
		t.Errorf("agent signing reported as %v", signing)
	}
	o.AgentSigning = nil

	// IdentityAgent none turns the agent off; the login then fails without asking twice.
	cfg := writeSSHConfig(t, "Host *\n  IdentityAgent none\n")
	o.SSHConfig = cfg
	o.Password = func() (string, error) { return "wrong", nil }
	var ae *AuthError
	if _, err := Dial(context.Background(), o); !errors.As(err, &ae) {
		t.Errorf("without agent: %v", err)
	}
	// IdentityAgent $VAR reads the socket from that variable.
	o.SSHConfig = writeSSHConfig(t, "Host 127.0.0.1\n  IdentityAgent $OTHER_SOCK\n")
	o.Getenv = func(k string) string { return map[string]string{"OTHER_SOCK": sock}[k] }
	o.Password = noPassword(t)
	dialT(t, o)
}

func TestSSHAgentKeysUsingUpAttemptsGetAHint(t *testing.T) {
	var keys []ed25519.PrivateKey
	for range 5 {
		priv, _ := newEd25519(t)
		keys = append(keys, priv)
	}
	sock := startAgent(t, keys...)

	// The agent's keys use up MaxAuthTries before the password is tried
	// (x/crypto's server lets the first MaxAuthTries key queries go free).
	s := newTestSSH(t, func(s *testSSH) { s.MaxAuthTries = 2 })
	o := sshOptions(t, s, map[string]string{"SSH_AUTH_SOCK": sock})
	o.Password = noPassword(t)
	_, err := Dial(context.Background(), o)
	var ae *AuthError
	if !errors.As(err, &ae) || !strings.Contains(err.Error(), "too many authentication failures") ||
		!strings.Contains(err.Error(), `ssh-agent offered 5 keys first; set "IdentitiesOnly yes"`) || !strings.Contains(err.Error(), `"Host 127.0.0.1"`) {
		t.Errorf("too many failures: %v", err)
	}

	// A wrong password after agent keys is just a wrong password.
	s = newTestSSH(t, nil)
	o = sshOptions(t, s, map[string]string{"SSH_AUTH_SOCK": sock})
	o.Password = func() (string, error) { return "wrong", nil }
	if _, err := Dial(context.Background(), o); !errors.As(err, &ae) || strings.Contains(err.Error(), "IdentitiesOnly") {
		t.Errorf("wrong password after agent keys: %v", err)
	}

	// Agent keys without a password to fall back on still get the hint.
	o.Password = nil
	if _, err := Dial(context.Background(), o); !errors.As(err, &ae) || !strings.Contains(err.Error(), "IdentityAgent none") {
		t.Errorf("agent keys, no password: %v", err)
	}

	// Without an agent a failed login stays as it was.
	o = sshOptions(t, s, nil)
	o.Password = func() (string, error) { return "wrong", nil }
	if _, err := Dial(context.Background(), o); !errors.As(err, &ae) || strings.Contains(err.Error(), "IdentitiesOnly") {
		t.Errorf("without agent: %v", err)
	}
}

func TestSSHIdentitiesOnlyFiltersAgentKeys(t *testing.T) {
	dir := t.TempDir()
	wanted := writeKey(t, filepath.Join(dir, "deploy_key"))
	otherPriv, otherPub := newEd25519(t)
	s := newTestSSH(t, func(s *testSSH) { s.Authorized = []ssh.PublicKey{wanted.PublicKey()} })

	// The key file is removed after the agent has it: only the .pub tells which agent key to offer.
	data, _ := os.ReadFile(filepath.Join(dir, "deploy_key"))
	raw, err := ssh.ParseRawPrivateKey(data)
	if err != nil {
		t.Fatal(err)
	}
	sock := startAgent(t, otherPriv, *raw.(*ed25519.PrivateKey))
	if err := os.Remove(filepath.Join(dir, "deploy_key")); err != nil {
		t.Fatal(err)
	}
	o := sshOptions(t, s, map[string]string{"SSH_AUTH_SOCK": sock})
	o.SSHConfig = writeSSHConfig(t, fmt.Sprintf("Host 127.0.0.1\n  IdentitiesOnly yes\n  IdentityFile %s\n", filepath.Join(dir, "deploy_key")))
	o.Password = noPassword(t)
	offered := func() bool {
		for _, fp := range s.Offered() {
			if fp == ssh.FingerprintSHA256(otherPub) {
				return true
			}
		}
		return false
	}
	dialT(t, o)
	if len(s.Offered()) == 0 || offered() {
		t.Errorf("IdentitiesOnly offered %v", s.Offered())
	}
	// Without IdentitiesOnly every agent key is offered.
	o.SSHConfig = writeSSHConfig(t, fmt.Sprintf("Host 127.0.0.1\n  IdentityFile %s\n", filepath.Join(dir, "deploy_key")))
	dialT(t, o)
	if !offered() {
		t.Error("the agent's other key was never offered")
	}
}

func TestSSHIdentityFileLogin(t *testing.T) {
	dir := t.TempDir()
	key := writeKey(t, filepath.Join(dir, "id_ed25519"))
	s := newTestSSH(t, func(s *testSSH) { s.Authorized = []ssh.PublicKey{key.PublicKey()}; s.Password = "" })
	o := sshOptions(t, s, nil)
	o.Password = noPassword(t)
	// No config file, but its folder holds the default identity files.
	o.SSHConfig = filepath.Join(dir, "config")
	dialT(t, o)
}

func TestSSHConfigSuppliesHostPortAndUser(t *testing.T) {
	s := newTestSSH(t, nil)
	o := sshOptions(t, s, nil)
	o.Endpoint = Endpoint{Protocol: SSH, Host: "shop"}
	o.SSHConfig = writeSSHConfig(t, fmt.Sprintf("Host shop\n  HostName 127.0.0.1\n  Port %d\n  User hoist\n  ServerAliveInterval 1\n", s.Port))
	dialT(t, o)

	// Explicit settings win over ~/.ssh/config.
	o.Endpoint.User = "nobody"
	var ae *AuthError
	if _, err := Dial(context.Background(), o); !errors.As(err, &ae) {
		t.Errorf("explicit user: %v", err)
	}
}

func TestSSHConfigRejectsProxyCommand(t *testing.T) {
	o := Options{Endpoint: Endpoint{Protocol: SSH, Host: "shop.invalid"}, Getenv: func(string) string { return "" }}
	o.SSHConfig = writeSSHConfig(t, "Host shop.invalid\n  ProxyCommand nc %h %p\n")
	if _, err := Dial(context.Background(), o); err == nil || !strings.Contains(err.Error(), "ProxyJump") {
		t.Errorf("err %v", err)
	}
}

func TestSSHProxyJumpTwoHops(t *testing.T) {
	jumpPriv, jumpPub := newEd25519(t)
	j1 := newTestSSH(t, func(s *testSSH) { s.Authorized = []ssh.PublicKey{jumpPub}; s.Password = "" })
	j2 := newTestSSH(t, func(s *testSSH) { s.Authorized = []ssh.PublicKey{jumpPub}; s.Password = "" })
	target := newTestSSH(t, nil)
	sock := startAgent(t, jumpPriv)

	o := sshOptions(t, target, map[string]string{"SSH_AUTH_SOCK": sock})
	o.Endpoint = Endpoint{Protocol: SSH, Host: "app", User: "hoist"}
	o.SSHConfig = writeSSHConfig(t, fmt.Sprintf(`Host app
  HostName 127.0.0.1
  Port %d
  ProxyJump hoist@127.0.0.1:%d,bastion2
Host bastion2
  HostName 127.0.0.1
  Port %d
  User hoist
`, target.Port, j1.Port, j2.Port))
	c := dialT(t, o)
	sh, _ := AsShell(c)
	if code, err := sh.Exec(context.Background(), "true", ExecOptions{}); code != 0 || err != nil {
		t.Fatalf("exec via jumps: %d %v", code, err)
	}
	if f := j1.Forwards(); len(f) != 1 || f[0] != j2.Addr {
		t.Errorf("first hop forwarded to %v, want %s", f, j2.Addr)
	}
	if f := j2.Forwards(); len(f) != 1 || f[0] != target.Addr {
		t.Errorf("second hop forwarded to %v, want %s", f, target.Addr)
	}
}

func TestSSHHostKeys(t *testing.T) {
	s := newTestSSH(t, nil)
	o := sshOptions(t, s, nil)
	o.HostKeys.TrustNew = false
	if _, err := Dial(context.Background(), o); err == nil || !strings.Contains(err.Error(), "unknown host key") {
		t.Fatalf("unknown key: %v", err)
	}
	o.HostKeys.TrustNew = true
	dialT(t, o)
	o.HostKeys.TrustNew = false
	dialT(t, o) // saved on the first trusted login

	other := newSigner(t)
	line := knownhosts.Line([]string{knownhosts.Normalize(s.Addr)}, other.PublicKey())
	if err := os.WriteFile(o.HostKeys.SaveTo, []byte(line+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var changed *HostKeyChangedError
	if _, err := Dial(context.Background(), o); !errors.As(err, &changed) {
		t.Errorf("changed key: %v", err)
	}
}

func writeSSHConfig(t *testing.T, content string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "config")
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestSSHConfigExpandsTokensAndJumps(t *testing.T) {
	cfg := loadSSHConfig(writeSSHConfig(t, "Host shop\n  HostName %h.example.invalid\n  User deploy\n  IdentityFile ~/.ssh/%r@%h\n  IdentityAgent ~/agent.sock\nHost j\n  HostName jump.example.invalid\n"),
		func(k string) string { return map[string]string{"HOME": "/home/me"}[k] }, func(string) {})
	h, err := cfg.resolve("shop", 0, "")
	if err != nil {
		t.Fatal(err)
	}
	if h.hostname != "shop.example.invalid" || h.port != 22 || h.user != "deploy" || h.agent != "/home/me/agent.sock" || !h.agentSet ||
		len(h.identityFiles) != 1 || h.identityFiles[0] != "/home/me/.ssh/deploy@shop.example.invalid" {
		t.Errorf("%+v", h)
	}
	j, err := cfg.jump("ops@j:2200")
	if err != nil || j.hostname != "jump.example.invalid" || j.port != 2200 || j.user != "ops" {
		t.Errorf("%+v %v", j, err)
	}
	if _, err := cfg.jump("ops@:22"); err == nil {
		t.Error("empty jump host accepted")
	}
}

func TestSSHExplicitJumpsWithTheirOwnLogins(t *testing.T) {
	jumpPriv, jumpPub := newEd25519(t)
	keyFile := filepath.Join(t.TempDir(), "jump_key")
	writeKey(t, keyFile) // a key the first jump does not know, then the password
	j1 := newTestSSH(t, func(s *testSSH) { s.Password = "jump-pw" })
	j2 := newTestSSH(t, func(s *testSSH) { s.Authorized = []ssh.PublicKey{jumpPub}; s.Password = "" })
	target := newTestSSH(t, nil)
	sock := startAgent(t, jumpPriv)

	o := sshOptions(t, target, nil)
	// ProxyJump in the ssh config is replaced by the explicit chain.
	o.SSHConfig = writeSSHConfig(t, "Host 127.0.0.1\n  ProxyJump nowhere.invalid\n")
	var asked []string
	o.Jumps = []Jump{
		{Host: "127.0.0.1", Port: j1.Port, User: "hoist", PrivateKey: keyFile,
			Password: func() (string, error) { asked = append(asked, "jump"); return "jump-pw", nil }},
		{Host: "127.0.0.1", Port: j2.Port, User: "hoist", Agent: sock, Password: noPassword(t)},
	}
	o.Password = func() (string, error) { asked = append(asked, "target"); return "pw", nil }
	c := dialT(t, o)
	if _, err := c.List(context.Background(), "."); err != nil {
		t.Fatal(err)
	}
	if f := j1.Forwards(); len(f) != 1 || f[0] != j2.Addr {
		t.Errorf("first hop forwarded to %v, want %s", f, j2.Addr)
	}
	if f := j2.Forwards(); len(f) != 1 || f[0] != target.Addr {
		t.Errorf("second hop forwarded to %v, want %s", f, target.Addr)
	}
	if strings.Join(asked, ",") != "jump,target" {
		t.Errorf("passwords asked: %v", asked)
	}

	// A wrong jump password names the jump host.
	o.Jumps[0].Password = func() (string, error) { return "wrong", nil }
	_, err := Dial(context.Background(), o)
	var ae *AuthError
	if !errors.As(err, &ae) || !strings.Contains(err.Error(), "jump host 127.0.0.1") {
		t.Errorf("wrong jump password: %v", err)
	}
}

func TestSSHAgentOption(t *testing.T) {
	priv, pub := newEd25519(t)
	s := newTestSSH(t, func(s *testSSH) { s.Authorized = []ssh.PublicKey{pub}; s.Password = "" })
	sock := startAgent(t, priv)
	o := sshOptions(t, s, map[string]string{"SSH_AUTH_SOCK": filepath.Join(t.TempDir(), "none")})
	o.Password = noPassword(t)
	o.Agent = sock
	dialT(t, o)
}

func TestSSHKeyboardInteractive(t *testing.T) {
	s := newTestSSH(t, func(s *testSSH) {
		s.Password = ""
		s.Questions = []string{"Password: ", "Verification code: "}
		s.Replies = []string{"pw", "123456"}
	})
	o := sshOptions(t, s, nil)

	// Without interactive, only password questions are answered.
	_, err := Dial(context.Background(), o)
	if err == nil || !strings.Contains(err.Error(), "interactive_auth") {
		t.Fatalf("without interactive: %v", err)
	}

	// Nobody to ask: the error says so.
	o.Interactive = true
	_, err = Dial(context.Background(), o)
	if err == nil || !strings.Contains(err.Error(), `asks "Verification code:"`) || !strings.Contains(err.Error(), "nobody can answer") {
		t.Fatalf("without a person: %v", err)
	}

	// The person answers the second factor; the password comes from Password.
	var questions []string
	o.Prompt = func(host, q string, echo bool) (string, error) {
		questions = append(questions, host+" "+q)
		return "123456", nil
	}
	dialT(t, o)
	if len(questions) != 1 || questions[0] != "127.0.0.1 Verification code: " {
		t.Errorf("asked %q", questions)
	}

	// Predefined answers come first, in order.
	o.Prompt = nil
	o.Password = nil
	o.Answers = []string{"pw", "123456"}
	dialT(t, o)
}

func TestSSHPromptHoldsTheLoginTimeout(t *testing.T) {
	s := newTestSSH(t, func(s *testSSH) {
		s.Password = ""
		s.Questions = []string{"Verification code: "}
		s.Replies = []string{"42"}
	})
	o := sshOptions(t, s, nil)
	o.Timeout = 300 * time.Millisecond
	o.Interactive = true
	o.Prompt = func(string, string, bool) (string, error) {
		time.Sleep(600 * time.Millisecond) // a person typing
		return "42", nil
	}
	dialT(t, o)
}
