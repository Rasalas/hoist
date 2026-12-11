//go:build integration

package remote

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/pem"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
)

// installKey makes key the only authorized key of hoist on service.
func installKey(t *testing.T, service string, key ssh.PublicKey) {
	t.Helper()
	cmd := exec.Command("docker", "compose", "-f", composeFile, "exec", "-T", service, "sh", "-c",
		"cat > /home/hoist/.ssh/authorized_keys && chown hoist /home/hoist/.ssh/authorized_keys && chmod 600 /home/hoist/.ssh/authorized_keys")
	cmd.Stdin = bytes.NewReader(ssh.MarshalAuthorizedKey(key))
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("install key: %v %s", err, out)
	}
}

func shellDial(t *testing.T, o Options) ShellClient {
	t.Helper()
	c, err := Dial(context.Background(), o)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	sh, ok := AsShell(c)
	if !ok {
		t.Fatalf("%T is not a shell client", c)
	}
	return sh
}

func TestSSHPasswordShellAndFiles(t *testing.T) {
	pw, asked := password("hoistpw")
	sh := shellDial(t, Options{Endpoint: target(SSH, 2223), Password: pw, HostKeys: trustAll(t)})
	if *asked != 1 || sh.Security() != "SSH" || sh.Plaintext() {
		t.Errorf("asked=%d security=%q", *asked, sh.Security())
	}
	exercise(t, sh)

	var out, errOut bytes.Buffer
	code, err := sh.Exec(ctx, `cat > in.txt && sha256sum in.txt && php -v && composer --version && tar --version | head -1 && command -v rsync && command -v gzip && echo err >&2 && exit 7`,
		ExecOptions{Dir: "www", Stdin: strings.NewReader("hello\n"), Stdout: &out, Stderr: &errOut})
	if err != nil || code != 7 {
		t.Fatalf("exec: %d %v\n%s%s", code, err, out.String(), errOut.String())
	}
	for _, want := range []string{"5891b5b522d5df086d0ff0b110fbd9d21bb4fc7163af34d08286a2e846f6be03  in.txt", "PHP 8.3.0", "Composer version", "tar (GNU tar)", "rsync", "gzip"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("stdout lacks %q:\n%s", want, out.String())
		}
	}
	if errOut.String() != "err\n" {
		t.Errorf("stderr %q", errOut.String())
	}
	if code, err := sh.Exec(ctx, "test \"$PWD\" = \"$HOME/www\" && test \"$A\" = \"x y\"", ExecOptions{Dir: "www", Env: map[string]string{"A": "x y"}}); code != 0 || err != nil {
		t.Errorf("dir and env: %d %v", code, err)
	}
}

func TestSSHSymlinkSwitch(t *testing.T) {
	pw, _ := password("hoistpw")
	sh := shellDial(t, Options{Endpoint: target(SSH, 2223), Password: pw, HostKeys: trustAll(t)})
	root := fmt.Sprintf("www/switch-%d", time.Now().UnixNano())
	for _, r := range []string{"a", "b"} {
		if err := sh.MkdirAll(ctx, root+"/releases/"+r); err != nil {
			t.Fatal(err)
		}
		if err := sh.Upload(ctx, strings.NewReader(r), root+"/releases/"+r+"/index.php"); err != nil {
			t.Fatal(err)
		}
	}
	if err := sh.Symlink(ctx, "releases/a", root+"/current"); err != nil {
		t.Fatal(err)
	}
	if got, err := sh.ReadLink(ctx, root+"/current"); err != nil || got != "releases/a" {
		t.Fatalf("readlink %q %v", got, err)
	}
	if err := sh.Symlink(ctx, "releases/b", root+"/.current.hoist-1.tmp"); err != nil {
		t.Fatal(err)
	}
	if err := sh.PosixRename(ctx, root+"/.current.hoist-1.tmp", root+"/current"); err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	if err := sh.Download(ctx, root+"/current/index.php", &buf, 0); err != nil || buf.String() != "b" {
		t.Errorf("after switch: %q %v", buf.String(), err)
	}
	var out bytes.Buffer
	if code, err := sh.Exec(ctx, "readlink "+ShellQuote(root+"/current"), ExecOptions{Stdout: &out}); code != 0 || err != nil || out.String() != "releases/b\n" {
		t.Errorf("readlink on the server: %q %d %v", out.String(), code, err)
	}
	es, err := sh.List(ctx, root)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range es {
		if e.Name == "current" && (!e.IsLink || !e.IsDir) {
			t.Errorf("current listed as %+v", e)
		}
	}
}

func TestSSHKeyAndAgentLogins(t *testing.T) {
	_, priv, _ := ed25519.GenerateKey(rand.Reader)
	block, err := ssh.MarshalPrivateKey(priv, "")
	if err != nil {
		t.Fatal(err)
	}
	keyFile := filepath.Join(t.TempDir(), "id_ed25519")
	if err := os.WriteFile(keyFile, pem.EncodeToMemory(block), 0o600); err != nil {
		t.Fatal(err)
	}
	signer, _ := ssh.NewSignerFromKey(priv)
	installKey(t, "ssh", signer.PublicKey())

	pw, asked := password("never-used")
	tg := target(SSH, 2223)
	tg.PrivateKey = keyFile
	shellDial(t, Options{Endpoint: tg, Password: pw, HostKeys: trustAll(t)})

	sock := startAgent(t, priv)
	env := map[string]string{"SSH_AUTH_SOCK": sock}
	shellDial(t, Options{Endpoint: target(SSH, 2223), Password: pw, HostKeys: trustAll(t), Getenv: func(k string) string { return env[k] }})

	// ProxyJump through the container to its own sshd; the hop logs in with the agent.
	cfg := filepath.Join(t.TempDir(), "config")
	if err := os.WriteFile(cfg, []byte("Host inside\n  HostName localhost\n  Port 22\n  User hoist\n  ProxyJump hoist@localhost:2223\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	sh := shellDial(t, Options{Endpoint: Endpoint{Protocol: SSH, Host: "inside"}, Password: pw, HostKeys: trustAll(t),
		Getenv: func(k string) string { return env[k] }, SSHConfig: cfg})
	if code, err := sh.Exec(ctx, "true", ExecOptions{}); code != 0 || err != nil {
		t.Errorf("exec through ProxyJump: %d %v", code, err)
	}
	if *asked != 0 {
		t.Errorf("password asked %d times", *asked)
	}
}

func TestSSHAgainstSFTPOnlyServer(t *testing.T) {
	pw, _ := password("hoistpw")
	_, err := Dial(context.Background(), Options{Endpoint: target(SSH, 2222), Password: pw, HostKeys: trustAll(t)})
	if err == nil || !strings.Contains(err.Error(), `use protocol = "sftp"`) {
		t.Fatalf("want a hint to use sftp, got %v", err)
	}
	var ae *AuthError
	if errors.As(err, &ae) {
		t.Errorf("reported as a login failure: %v", err)
	}
}

// An explicit jump host with its own password: the ssh server forwards to
// the SFTP-only server by its compose service name.
func TestSSHJumpToTheSFTPServer(t *testing.T) {
	jumpPW, jumpAsked := password("hoistpw")
	pw, asked := password("hoistpw")
	o := Options{Endpoint: Endpoint{Protocol: SFTP, Host: "sftp", Port: 22, User: "hoist"}, Password: pw, HostKeys: trustAll(t),
		Jumps: []Jump{{Host: "localhost", Port: 2223, User: "hoist", Password: jumpPW}}}
	c, err := Dial(ctx, o)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if *jumpAsked != 1 || *asked != 1 {
		t.Errorf("passwords asked: jump %d, target %d", *jumpAsked, *asked)
	}
	if _, err := c.List(ctx, "."); err != nil {
		t.Fatal(err)
	}
}
