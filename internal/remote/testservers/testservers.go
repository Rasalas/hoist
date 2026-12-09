// Package testservers starts the Docker servers from testdata/servers for
// integration tests and dials them. Never point it at real hosts.
package testservers

import (
	"context"
	"crypto/x509"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/rasalas/hoist/internal/config"
	"github.com/rasalas/hoist/internal/remote"
)

// User and Password log in to every test server.
const (
	User     = "hoist"
	Password = "hoistpw"
)

// Server is one container.
type Server struct {
	Name     string // ftps, ftp, sftp
	Protocol string
	Port     int
}

// All lists FTPS (TLS required), plain FTP and SFTP.
var All = []Server{
	{"ftps", config.FTPS, 2121},
	{"ftp", config.FTP, 2122},
	{"sftp", config.SFTP, 2222},
}

// ComposeFile is the absolute path of testdata/servers/compose.yml.
func ComposeFile() string {
	_, file, _, _ := runtime.Caller(0)
	return filepath.Join(filepath.Dir(file), "..", "..", "..", "testdata", "servers", "compose.yml")
}

// Main brings the servers up, runs the tests and takes them down again
// unless HOIST_KEEP_SERVERS is set. Call it from TestMain.
func Main(m *testing.M) {
	if out, err := exec.Command("docker", "compose", "-f", ComposeFile(), "up", "-d", "--build").CombinedOutput(); err != nil {
		fmt.Fprintf(os.Stderr, "docker compose up: %v\n%s", err, out)
		os.Exit(1)
	}
	for _, s := range All {
		if err := waitBanner(fmt.Sprintf("127.0.0.1:%d", s.Port)); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
	}
	code := m.Run()
	if os.Getenv("HOIST_KEEP_SERVERS") == "" {
		_ = exec.Command("docker", "compose", "-f", ComposeFile(), "down", "-v").Run()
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

// Target describes s with the given remote root.
func (s Server) Target(root string) *config.Target {
	return &config.Target{Name: s.Name, Protocol: s.Protocol, Host: "localhost", Port: s.Port, User: User, RemoteRoot: root}
}

// Options are dial options that trust the container's certificate or key.
func (s Server) Options(t *testing.T, root string) remote.Options {
	t.Helper()
	o := remote.Options{
		Target:   s.Target(root),
		Password: func() (string, error) { return Password, nil },
		HostKeys: &remote.HostKeys{SaveTo: filepath.Join(t.TempDir(), "known_hosts"), TrustNew: true},
		Warn:     func(string) {},
	}
	if s.Protocol == config.FTPS {
		o.RootCAs = CertPool(t)
	}
	return o
}

// Dial connects to s and closes the client when the test ends.
func (s Server) Dial(t *testing.T, root string) remote.Client {
	t.Helper()
	c, err := remote.Dial(context.Background(), s.Options(t, root))
	if err != nil {
		t.Fatalf("dial %s: %v", s.Name, err)
	}
	t.Cleanup(func() { c.Close() })
	return c
}

// CertPool trusts the FTPS container's self-signed certificate.
func CertPool(t *testing.T) *x509.CertPool {
	t.Helper()
	out, err := exec.Command("docker", "compose", "-f", ComposeFile(), "exec", "-T", "ftps", "cat", "/etc/ssl/private/cert.pem").Output()
	if err != nil {
		t.Fatalf("read cert: %v", err)
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(out) {
		t.Fatal("bad cert")
	}
	return pool
}

// Root returns a fresh remote root below www for one test.
func Root(t *testing.T) string {
	return fmt.Sprintf("www/it-%d", time.Now().UnixNano())
}

// Each runs fn once per server as a subtest.
func Each(t *testing.T, fn func(t *testing.T, s Server)) {
	for _, s := range All {
		t.Run(s.Name, func(t *testing.T) { fn(t, s) })
	}
}
