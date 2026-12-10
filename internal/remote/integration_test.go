//go:build integration

// Integration tests against local Docker servers from testdata/servers.
// Run: go test -tags integration ./internal/remote/
// Set HOIST_KEEP_SERVERS=1 to leave the containers running afterwards.
package remote

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
)

var composeFile = filepath.Join("..", "..", "testdata", "servers", "compose.yml")

func TestMain(m *testing.M) {
	if out, err := exec.Command("docker", "compose", "-f", composeFile, "up", "-d", "--build").CombinedOutput(); err != nil {
		fmt.Fprintf(os.Stderr, "docker compose up: %v\n%s", err, out)
		os.Exit(1)
	}
	for _, addr := range []string{"127.0.0.1:2121", "127.0.0.1:2122", "127.0.0.1:2123", "127.0.0.1:2124", "127.0.0.1:2222"} {
		if err := waitBanner(addr); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
	}
	code := m.Run()
	if os.Getenv("HOIST_KEEP_SERVERS") == "" {
		_ = exec.Command("docker", "compose", "-f", composeFile, "down", "-v").Run()
	}
	os.Exit(code)
}

func waitBanner(addr string) error {
	deadline := time.Now().Add(60 * time.Second)
	for time.Now().Before(deadline) {
		c, err := net.DialTimeout("tcp", addr, time.Second)
		if err == nil {
			_ = c.SetReadDeadline(time.Now().Add(2 * time.Second))
			buf := make([]byte, 8)
			n, _ := c.Read(buf)
			c.Close()
			if n > 0 {
				return nil
			}
		}
		time.Sleep(300 * time.Millisecond)
	}
	return fmt.Errorf("server %s did not come up", addr)
}

// ctx is the context of every call in these tests.
var ctx = context.Background()

func target(proto string, port int) Endpoint {
	return Endpoint{Protocol: proto, Host: "localhost", Port: port, User: "hoist", VerifyTLS: true}
}

func password(pw string) (SecretFunc, *int) {
	n := 0
	return func() (string, error) { n++; return pw, nil }, &n
}

func trustAll(t *testing.T) *HostKeys {
	return &HostKeys{SaveTo: filepath.Join(t.TempDir(), "known_hosts"), TrustNew: true}
}

// ftpsServers are the FTP containers that require TLS; "ftp" (2122) is pure-ftpd without TLS.
var ftpsServers = []struct {
	service string
	port    int
}{{"ftps", 2121}, {"proftpd", 2123}, {"vsftpd", 2124}}

func containerCert(t *testing.T) *x509.CertPool { return serviceCert(t, "ftps") }

func serviceCert(t *testing.T, service string) *x509.CertPool {
	t.Helper()
	out, err := exec.Command("docker", "compose", "-f", composeFile, "exec", "-T", service, "cat", "/etc/ssl/private/cert.pem").Output()
	if err != nil {
		t.Fatalf("read cert: %v", err)
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(out) {
		t.Fatal("bad cert")
	}
	return pool
}

// exercise runs the common client contract: nested upload, overwrite, list, download, remove.
func exercise(t *testing.T, c Client) {
	t.Helper()
	dir := fmt.Sprintf("www/run-%d/a/b", time.Now().UnixNano())
	if err := c.MkdirAll(ctx, dir); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	file := dir + "/index.php"
	for _, content := range []string{"<?php echo 1;", "<?php echo 2; // overwritten"} {
		if err := c.Upload(ctx, strings.NewReader(content), file, true); err != nil {
			t.Fatalf("Upload: %v", err)
		}
	}
	if err := c.Upload(ctx, strings.NewReader(""), dir+"/empty.txt", false); err != nil {
		t.Fatalf("Upload empty without temp: %v", err)
	}
	entries, err := c.List(ctx, dir)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	names := map[string]int64{}
	for _, e := range entries {
		names[e.Name] = e.Size
	}
	if len(entries) != 2 || names["index.php"] != int64(len("<?php echo 2; // overwritten")) {
		t.Fatalf("unexpected listing (temp files left behind?): %+v", entries)
	}
	var buf bytes.Buffer
	if err := c.Download(ctx, file, &buf, 0); err != nil || buf.String() != "<?php echo 2; // overwritten" {
		t.Fatalf("Download = %q, %v", buf.String(), err)
	}
	buf.Reset()
	if err := c.Download(ctx, file, &buf, 5); err != nil || buf.String() != "<?php" {
		t.Fatalf("Download limited = %q, %v", buf.String(), err)
	}
	if err := c.Remove(ctx, file); err != nil {
		t.Fatalf("Remove: %v", err)
	}
	if err := c.Remove(ctx, file); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("Remove of a missing file = %v, want fs.ErrNotExist", err)
	}
	entries, _ = c.List(ctx, dir)
	if len(entries) != 1 {
		t.Fatalf("after remove: %+v", entries)
	}
	// The connection must still work after a limited download.
	if _, err := c.List(ctx, "www"); err != nil {
		t.Fatalf("List after partial download: %v", err)
	}

	// Dotfiles, spaces, umlauts and a file named -a (ProFTPD then reads
	// "LIST -a" as that file): listings must show all, Stat must find them.
	sp := dir + "/sub dir"
	if err := c.MkdirAll(ctx, sp); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{".htaccess", "-a", "ümlaut ä.txt"} {
		if err := c.Upload(ctx, strings.NewReader("deny"), sp+"/"+name, false); err != nil {
			t.Fatalf("upload %s: %v", name, err)
		}
	}
	if err := c.MkdirAll(ctx, sp+"/empty"); err != nil {
		t.Fatal(err)
	}
	entries, err = c.List(ctx, sp)
	got := map[string]bool{}
	for _, e := range entries {
		got[e.Name] = e.IsDir
	}
	if err != nil || len(entries) != 4 || got[".htaccess"] || got["-a"] || got["ümlaut ä.txt"] || !got["empty"] {
		t.Fatalf("List with space, dotfile, -a and umlaut = %+v, %v", entries, err)
	}
	if e, err := c.Stat(ctx, sp+"/.htaccess"); err != nil || e.Size != 4 || e.IsDir {
		t.Fatalf("Stat = %+v, %v", e, err)
	}
	if e, err := c.Stat(ctx, sp+"/ümlaut ä.txt"); err != nil || e.Size != 4 {
		t.Fatalf("Stat umlaut = %+v, %v", e, err)
	}
	if e, err := c.Stat(ctx, sp); err != nil || !e.IsDir {
		t.Fatalf("Stat folder = %+v, %v", e, err)
	}
	if _, err := c.Stat(ctx, sp+"/missing"); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("Stat missing = %v", err)
	}
	if es, err := c.List(ctx, sp+"/empty"); err != nil || len(es) != 0 {
		t.Fatalf("List empty dir = %+v, %v", es, err)
	}
	if _, err := c.List(ctx, dir+"/no-such-dir"); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("List missing dir = %v", err)
	}
	for _, name := range []string{"-a", "ümlaut ä.txt"} {
		if err := c.Remove(ctx, sp+"/"+name); err != nil {
			t.Fatal(err)
		}
	}
	if err := c.RemoveDir(ctx, sp+"/empty"); err != nil {
		t.Fatal(err)
	}
	// Rename replaces an existing file; RemoveDir removes empty folders only.
	if err := c.Upload(ctx, strings.NewReader("new"), sp+"/.x.hoist-1.tmp", false); err != nil {
		t.Fatal(err)
	}
	if err := c.Rename(ctx, sp+"/.x.hoist-1.tmp", sp+"/.htaccess"); err != nil {
		t.Fatalf("Rename over existing: %v", err)
	}
	buf.Reset()
	if err := c.Download(ctx, sp+"/.htaccess", &buf, 0); err != nil || buf.String() != "new" {
		t.Fatalf("after rename = %q, %v", buf.String(), err)
	}
	if err := c.RemoveDir(ctx, sp); err == nil {
		t.Fatal("RemoveDir of a non-empty folder must fail")
	}
	if err := c.Remove(ctx, sp+"/.htaccess"); err != nil {
		t.Fatal(err)
	}
	if err := c.RemoveDir(ctx, sp); err != nil {
		t.Fatalf("RemoveDir: %v", err)
	}
}

func TestSFTPPassword(t *testing.T) {
	pw, asked := password("hoistpw")
	c, err := Dial(context.Background(), Options{Endpoint: target(SFTP, 2222), Password: pw, HostKeys: trustAll(t)})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if *asked != 1 || c.Security() != "SFTP" || c.Plaintext() {
		t.Errorf("asked=%d security=%q", *asked, c.Security())
	}
	exercise(t, c)
}

func TestSFTPWrongPassword(t *testing.T) {
	pw, _ := password("wrong")
	_, err := Dial(context.Background(), Options{Endpoint: target(SFTP, 2222), Password: pw, HostKeys: trustAll(t)})
	var ae *AuthError
	if !errors.As(err, &ae) {
		t.Fatalf("expected AuthError, got %v", err)
	}
}

func TestSFTPHostKeys(t *testing.T) {
	kh := filepath.Join(t.TempDir(), "known_hosts")
	pw, _ := password("hoistpw")
	tg := target(SFTP, 2222)

	// Unknown key without a way to ask is rejected.
	if _, err := Dial(context.Background(), Options{Endpoint: tg, Password: pw, HostKeys: &HostKeys{SaveTo: kh}}); err == nil || !strings.Contains(err.Error(), "unknown host key") {
		t.Fatalf("expected unknown host key error, got %v", err)
	}
	// Confirming saves it.
	var seen HostKeyQuestion
	hk := &HostKeys{SaveTo: kh, Confirm: func(q HostKeyQuestion) (bool, error) { seen = q; return true, nil }}
	c, err := Dial(context.Background(), Options{Endpoint: tg, Password: pw, HostKeys: hk})
	if err != nil {
		t.Fatal(err)
	}
	c.Close()
	if !strings.HasPrefix(seen.Fingerprint, "SHA256:") {
		t.Errorf("question = %+v", seen)
	}
	// Known now: no question.
	hk.Confirm = func(HostKeyQuestion) (bool, error) { t.Fatal("asked again"); return false, nil }
	c, err = Dial(context.Background(), Options{Endpoint: tg, Password: pw, HostKeys: hk})
	if err != nil {
		t.Fatal(err)
	}
	c.Close()
	// A different recorded key is a hard failure.
	_, other, _ := ed25519.GenerateKey(rand.Reader)
	signer, _ := ssh.NewSignerFromKey(other)
	line := fmt.Sprintf("[localhost]:2222 %s", strings.TrimSpace(string(ssh.MarshalAuthorizedKey(signer.PublicKey()))))
	if err := os.WriteFile(kh, []byte(line+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err = Dial(context.Background(), Options{Endpoint: tg, Password: pw, HostKeys: &HostKeys{SaveTo: kh, TrustNew: true}})
	var changed *HostKeyChangedError
	if !errors.As(err, &changed) {
		t.Fatalf("expected HostKeyChangedError, got %v", err)
	}
}

func TestSFTPEncryptedKeyDoesNotAskPassword(t *testing.T) {
	pub, priv, _ := ed25519.GenerateKey(rand.Reader)
	block, err := ssh.MarshalPrivateKeyWithPassphrase(priv, "", []byte("phrase"))
	if err != nil {
		t.Fatal(err)
	}
	keyFile := filepath.Join(t.TempDir(), "id_ed25519")
	if err := os.WriteFile(keyFile, pem.EncodeToMemory(block), 0o600); err != nil {
		t.Fatal(err)
	}
	sshPub, _ := ssh.NewPublicKey(pub)
	authorized := string(ssh.MarshalAuthorizedKey(sshPub))
	cmd := exec.Command("docker", "compose", "-f", composeFile, "exec", "-T", "sftp", "sh", "-c",
		"cat > /home/hoist/.ssh/authorized_keys && chown hoist /home/hoist/.ssh/authorized_keys && chmod 600 /home/hoist/.ssh/authorized_keys")
	cmd.Stdin = strings.NewReader(authorized)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("install key: %v %s", err, out)
	}
	tg := target(SFTP, 2222)
	tg.PrivateKey = keyFile
	pw, asked := password("never-used")
	phrase, phraseAsked := password("phrase")
	c, err := Dial(context.Background(), Options{Endpoint: tg, Password: pw, Passphrase: phrase, HostKeys: trustAll(t)})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if *asked != 0 || *phraseAsked != 1 {
		t.Errorf("password asked %d times, passphrase %d times", *asked, *phraseAsked)
	}
}

// TestFTPSVerified runs the client contract against pure-ftpd, ProFTPD and vsftpd.
func TestFTPSVerified(t *testing.T) {
	for _, srv := range ftpsServers {
		t.Run(srv.service, func(t *testing.T) {
			pw, _ := password("hoistpw")
			var warns []string
			c, err := Dial(context.Background(), Options{Endpoint: target(FTPS, srv.port), Password: pw, RootCAs: serviceCert(t, srv.service), Warn: func(s string) { warns = append(warns, s) }})
			if err != nil {
				t.Fatal(err)
			}
			defer c.Close()
			if c.Security() != "FTP over explicit TLS (verified)" || len(warns) != 0 {
				t.Errorf("security=%q warns=%v", c.Security(), warns)
			}
			exercise(t, c)
			t.Logf("listing method: %s", c.(*ftpClient).ListMethod())
		})
	}
}

// TestTLSServerNameAgainstContainers dials by IP and verifies against the
// certificate's DNS name, like a shared host whose certificate names the provider.
func TestTLSServerNameAgainstContainers(t *testing.T) {
	for _, srv := range ftpsServers {
		t.Run(srv.service, func(t *testing.T) {
			pw, _ := password("hoistpw")
			tg := target(FTPS, srv.port)
			tg.Host, tg.TLSServerName = "127.0.0.1", "localhost"
			c, err := Dial(context.Background(), Options{Endpoint: tg, Password: pw, RootCAs: serviceCert(t, srv.service)})
			if err != nil {
				t.Fatal(err)
			}
			defer c.Close()
			if c.Security() != "FTP over explicit TLS (verified)" {
				t.Errorf("security = %q", c.Security())
			}
			exercise(t, c)
		})
	}
}

func TestFTPSRejectsUntrustedCert(t *testing.T) {
	pw, asked := password("hoistpw")
	_, err := Dial(context.Background(), Options{Endpoint: target(FTPS, 2121), Password: pw})
	if err == nil || !isCertError(err) {
		t.Fatalf("expected certificate error, got %v", err)
	}
	if *asked != 0 {
		t.Error("password must not be requested before TLS is established")
	}
}

func TestFTPSRequiredFailsOnPlainServer(t *testing.T) {
	pw, _ := password("hoistpw")
	if _, err := Dial(context.Background(), Options{Endpoint: target(FTPS, 2122), Password: pw}); err == nil {
		t.Fatal("expected failure: ftps must not fall back to plaintext")
	}
}

func TestFTPPrefersTLS(t *testing.T) {
	pw, _ := password("hoistpw")
	var warns []string
	c, err := Dial(context.Background(), Options{Endpoint: target(FTP, 2121), Password: pw, Warn: func(s string) { warns = append(warns, s) }})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if c.Plaintext() || !strings.Contains(c.Security(), "not verified") {
		t.Errorf("security = %q", c.Security())
	}
	if len(warns) != 1 || !strings.Contains(warns[0], "certificate") {
		t.Errorf("warns = %v", warns)
	}
	exercise(t, c)
}

func TestFTPFallsBackToPlaintextWithWarning(t *testing.T) {
	pw, _ := password("hoistpw")
	var warns []string
	c, err := Dial(context.Background(), Options{Endpoint: target(FTP, 2122), Password: pw, Warn: func(s string) { warns = append(warns, s) }})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if !c.Plaintext() || len(warns) != 1 || !strings.Contains(warns[0], "plaintext") {
		t.Errorf("plaintext=%v warns=%v", c.Plaintext(), warns)
	}
	exercise(t, c)
}

func TestFTPWrongPassword(t *testing.T) {
	pw, _ := password("wrong")
	_, err := Dial(context.Background(), Options{Endpoint: target(FTPS, 2121), Password: pw, RootCAs: containerCert(t)})
	var ae *AuthError
	if !errors.As(err, &ae) {
		t.Fatalf("expected AuthError, got %v", err)
	}
}

// TestFTPReconnectsAfterServerDropsSession kills the server side of the
// session, as an idle timeout would, and expects browse reads to recover.
func TestFTPReconnectsAfterServerDropsSession(t *testing.T) {
	for _, svc := range []struct {
		name string
		port int
	}{{"ftp", 2122}, {"ftps", 2121}, {"proftpd", 2123}, {"vsftpd", 2124}} {
		t.Run(svc.name, func(t *testing.T) {
			pw, _ := password("hoistpw")
			opts := Options{Endpoint: target(FTP, svc.port), Password: pw, Warn: func(string) {}}
			c, err := Dial(context.Background(), opts)
			if err != nil {
				t.Fatal(err)
			}
			dials := 0
			rc := Reconnecting(c, DialFunc(func(ctx context.Context) (Client, error) { dials++; return Dial(ctx, opts) }))
			defer rc.Close()
			if _, err := rc.List(ctx, "www"); err != nil {
				t.Fatal(err)
			}
			if out, err := exec.Command("docker", "compose", "-f", composeFile, "exec", "-T", svc.name, "pkill", "-P", "1").CombinedOutput(); err != nil {
				t.Fatalf("drop sessions: %v\n%s", err, out)
			}
			time.Sleep(200 * time.Millisecond)
			if _, err := rc.List(ctx, "www"); err != nil {
				t.Fatalf("List after the server dropped the session: %v", err)
			}
			if _, err := rc.Stat(ctx, "www"); err != nil && !errors.Is(err, fs.ErrNotExist) {
				t.Fatalf("Stat after reconnect: %v", err)
			}
			if dials != 1 {
				t.Errorf("redials = %d, want 1", dials)
			}
		})
	}
}
