package remote

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/binary"
	"encoding/pem"
	"errors"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/agent"

	"github.com/rasalas/hoist/internal/proctree"
)

// testSSH is an in-process SSH server: password and public key logins,
// exec through the local sh in Dir, SFTP on Dir, and direct-tcpip for ProxyJump.
// Without a sh (Windows without Git for Windows) it answers echo and true itself.
type testSSH struct {
	Addr    string
	Port    int
	Dir     string
	HostKey ssh.Signer
	// Authorized public keys; Password is accepted for user "hoist".
	Authorized []ssh.PublicKey
	Password   string
	// NoShell answers exec without running anything, like ForceCommand internal-sftp.
	NoShell bool
	// MaxAuthTries disconnects after that many failed attempts (0: x/crypto's default of 6).
	MaxAuthTries int
	// Questions are asked keyboard-interactive; Replies are the answers that log in.
	Questions []string
	Replies   []string

	sh       string // "" without a sh on this machine
	mu       sync.Mutex
	offered  []string // fingerprints of every public key a client offered
	forwards []string // direct-tcpip destinations
	logins   int
	conns    []net.Conn
	wg       sync.WaitGroup
}

func newTestSSH(t *testing.T, configure func(*testSSH)) *testSSH {
	t.Helper()
	s := &testSSH{Dir: t.TempDir(), HostKey: newSigner(t), Password: "pw"}
	s.sh, _ = proctree.Shell()
	if configure != nil {
		configure(s)
	}
	cfg := &ssh.ServerConfig{
		MaxAuthTries: s.MaxAuthTries,
		PasswordCallback: func(m ssh.ConnMetadata, pw []byte) (*ssh.Permissions, error) {
			if m.User() == "hoist" && s.Password != "" && string(pw) == s.Password {
				return nil, nil
			}
			return nil, errDenied
		},
		PublicKeyCallback: func(m ssh.ConnMetadata, k ssh.PublicKey) (*ssh.Permissions, error) {
			s.mu.Lock()
			s.offered = append(s.offered, ssh.FingerprintSHA256(k))
			s.mu.Unlock()
			for _, a := range s.Authorized {
				if string(a.Marshal()) == string(k.Marshal()) {
					return nil, nil
				}
			}
			return nil, errDenied
		},
	}
	if len(s.Questions) > 0 {
		cfg.KeyboardInteractiveCallback = func(m ssh.ConnMetadata, ask ssh.KeyboardInteractiveChallenge) (*ssh.Permissions, error) {
			echos := make([]bool, len(s.Questions))
			got, err := ask(m.User(), "", s.Questions, echos)
			if err != nil || strings.Join(got, "\n") != strings.Join(s.Replies, "\n") {
				return nil, errDenied
			}
			return nil, nil
		}
	}
	cfg.AddHostKey(s.HostKey)
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	// Runs before Dir is removed: Windows keeps a folder that a command or an
	// open file still uses.
	t.Cleanup(func() {
		l.Close()
		s.mu.Lock()
		for _, c := range s.conns {
			c.Close()
		}
		s.mu.Unlock()
		s.wg.Wait()
	})
	s.Addr = l.Addr().String()
	s.Port = l.Addr().(*net.TCPAddr).Port
	s.wg.Go(func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			s.mu.Lock()
			s.conns = append(s.conns, c)
			s.mu.Unlock()
			s.wg.Go(func() { s.serve(c, cfg) })
		}
	})
	return s
}

// needShell skips a test that runs real shell commands on a machine without sh.
func (s *testSSH) needShell(t *testing.T) {
	t.Helper()
	if s.sh == "" {
		t.Skip("the test server runs commands with sh, and there is none here (on Windows: Git for Windows)")
	}
}

var errDenied = &net.AddrError{Err: "denied"}

func (s *testSSH) Offered() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.offered...)
}

func (s *testSSH) Forwards() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.forwards...)
}

func (s *testSSH) serve(c net.Conn, cfg *ssh.ServerConfig) {
	conn, chans, reqs, err := ssh.NewServerConn(c, cfg)
	if err != nil {
		c.Close()
		return
	}
	defer conn.Close()
	s.mu.Lock()
	s.logins++
	s.mu.Unlock()
	go func() {
		for r := range reqs {
			if r.WantReply {
				_ = r.Reply(r.Type == "keepalive@openssh.com", nil)
			}
		}
	}()
	for nc := range chans {
		switch nc.ChannelType() {
		case "session":
			ch, creqs, err := nc.Accept()
			if err != nil {
				continue
			}
			s.wg.Go(func() { s.session(ch, creqs) })
		case "direct-tcpip":
			var d struct {
				Host     string
				Port     uint32
				OrigHost string
				OrigPort uint32
			}
			if err := ssh.Unmarshal(nc.ExtraData(), &d); err != nil {
				_ = nc.Reject(ssh.ConnectionFailed, err.Error())
				continue
			}
			to := net.JoinHostPort(d.Host, strconv.Itoa(int(d.Port)))
			s.mu.Lock()
			s.forwards = append(s.forwards, to)
			s.mu.Unlock()
			out, err := net.Dial("tcp", to)
			if err != nil {
				_ = nc.Reject(ssh.ConnectionFailed, err.Error())
				continue
			}
			ch, creqs, err := nc.Accept()
			if err != nil {
				out.Close()
				continue
			}
			go ssh.DiscardRequests(creqs)
			go func() { _, _ = io.Copy(ch, out); ch.Close() }()
			go func() { _, _ = io.Copy(out, ch); out.Close() }()
		default:
			_ = nc.Reject(ssh.UnknownChannelType, "no")
		}
	}
}

func (s *testSSH) session(ch ssh.Channel, reqs <-chan *ssh.Request) {
	defer ch.Close()
	for r := range reqs {
		switch r.Type {
		case "exec":
			var p struct{ Cmd string }
			_ = ssh.Unmarshal(r.Payload, &p)
			_ = r.Reply(true, nil)
			code := s.exec(p.Cmd, ch, reqs)
			var status [4]byte
			binary.BigEndian.PutUint32(status[:], uint32(code))
			_, _ = ch.SendRequest("exit-status", false, status[:])
			return
		case "subsystem":
			var p struct{ Name string }
			_ = ssh.Unmarshal(r.Payload, &p)
			if p.Name != "sftp" {
				_ = r.Reply(false, nil)
				continue
			}
			_ = r.Reply(true, nil)
			srv, err := sftp.NewServer(ch, sftp.WithServerWorkingDirectory(s.Dir))
			if err == nil {
				_ = srv.Serve()
			}
			return
		default:
			if r.WantReply {
				_ = r.Reply(false, nil)
			}
		}
	}
}

func newSigner(t *testing.T) ssh.Signer {
	t.Helper()
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	s, err := ssh.NewSignerFromKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// writeKey saves a fresh unencrypted key and its .pub next to it.
func writeKey(t *testing.T, path string) ssh.Signer {
	t.Helper()
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	block, err := ssh.MarshalPrivateKey(priv, "")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, pem.EncodeToMemory(block), 0o600); err != nil {
		t.Fatal(err)
	}
	s, err := ssh.NewSignerFromKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path+".pub", ssh.MarshalAuthorizedKey(s.PublicKey()), 0o600); err != nil {
		t.Fatal(err)
	}
	return s
}

// exec runs line in Dir; the command and its children end when the client
// signals or closes the session.
func (s *testSSH) exec(line string, ch ssh.Channel, reqs <-chan *ssh.Request) int {
	switch {
	case s.NoShell:
		go ssh.DiscardRequests(reqs)
		return 0
	case s.sh == "":
		go ssh.DiscardRequests(reqs)
		if line == "true" {
			return 0
		}
		if rest, ok := strings.CutPrefix(line, "echo "); ok {
			_, _ = io.WriteString(ch, rest+"\n")
			return 0
		}
		_, _ = io.WriteString(ch.Stderr(), "no sh for "+line+"\n")
		return 127
	}
	cmd := exec.Command(s.sh, "-c", line)
	cmd.Dir, cmd.Stdin, cmd.Stdout, cmd.Stderr = s.Dir, ch, ch, ch.Stderr()
	cmd.Env = []string{"PATH=" + os.Getenv("PATH")}
	for _, k := range []string{"SYSTEMROOT", "TEMP", "TMP"} { // Windows: what Git's sh needs
		if v, ok := os.LookupEnv(k); ok {
			cmd.Env = append(cmd.Env, k+"="+v)
		}
	}
	cmd.WaitDelay = time.Second // stdin is the channel, which may never end
	tree, err := proctree.Start(cmd, true)
	if err != nil {
		go ssh.DiscardRequests(reqs)
		return 255
	}
	defer tree.Close()
	done := make(chan struct{})
	go func() {
		for {
			select {
			case r, ok := <-reqs:
				if !ok || r.Type == "signal" {
					tree.Kill()
				}
				if !ok {
					return
				}
				if r.WantReply {
					_ = r.Reply(false, nil)
				}
			case <-done:
				ssh.DiscardRequests(reqs)
				return
			}
		}
	}()
	err = cmd.Wait()
	close(done)
	var ee *exec.ExitError
	switch {
	case errors.As(err, &ee):
		return ee.ExitCode()
	case err != nil && !errors.Is(err, exec.ErrWaitDelay):
		return 255
	}
	return 0
}

// startAgent serves keys on a fresh unix socket and returns its path.
func startAgent(t *testing.T, keys ...ed25519.PrivateKey) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "hag")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	sock := filepath.Join(dir, "a.sock")
	l, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	ring := agent.NewKeyring()
	for _, k := range keys {
		if err := ring.Add(agent.AddedKey{PrivateKey: k}); err != nil {
			t.Fatal(err)
		}
	}
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go func() { _ = agent.ServeAgent(ring, c); c.Close() }()
		}
	}()
	return sock
}

func newEd25519(t *testing.T) (ed25519.PrivateKey, ssh.PublicKey) {
	t.Helper()
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	pub, err := ssh.NewPublicKey(priv.Public())
	if err != nil {
		t.Fatal(err)
	}
	return priv, pub
}
