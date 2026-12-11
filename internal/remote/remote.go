// Package remote talks to FTP, FTPS, SFTP and SSH servers.
package remote

import (
	"context"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"path"
	"strconv"
	"strings"
	"time"
)

// Entry is one item in a remote directory listing.
type Entry struct {
	Name    string
	Path    string
	Size    int64
	ModTime time.Time
	IsDir   bool
	IsLink  bool
	Mode    fs.FileMode // zero when the server does not report it
	// LinkTarget is where a link points, when the caller read it (hoist ls, browse).
	LinkTarget string
}

// Client is a connected session. Implementations are not safe for concurrent use.
type Client interface {
	List(ctx context.Context, dir string) ([]Entry, error)
	// Stat describes one file; a missing file yields an error matching fs.ErrNotExist.
	Stat(ctx context.Context, p string) (Entry, error)
	MkdirAll(ctx context.Context, dir string) error
	// Upload writes r to remotePath, replacing an existing file.
	Upload(ctx context.Context, r io.Reader, remotePath string) error
	// Download copies up to limit bytes (0 = all) of remotePath to w.
	Download(ctx context.Context, remotePath string, w io.Writer, limit int64) error
	Remove(ctx context.Context, remotePath string) error
	// Rename moves from to to. Whether it replaces an existing file at to
	// depends on the server; meta.Replace handles both.
	Rename(ctx context.Context, from, to string) error
	// RemoveDir removes an empty directory.
	RemoveDir(ctx context.Context, dir string) error
	Close() error
	// Security describes the transport, e.g. "SFTP" or "FTP over TLS (verified)".
	Security() string
	// Plaintext reports whether credentials and data travel unencrypted.
	Plaintext() bool
}

// Protocols an Endpoint can use.
const (
	FTP          = "ftp"           // explicit TLS attempted first, plaintext fallback
	FTPS         = "ftps"          // explicit TLS required
	FTPSImplicit = "ftps-implicit" // implicit TLS
	SFTP         = "sftp"
	SSH          = "ssh" // SFTP plus commands; see ShellClient
)

// Endpoint is where and as whom to log in. Port is the effective port.
type Endpoint struct {
	Protocol   string
	Host       string
	Port       int    // 0 on sftp and ssh: ~/.ssh/config, else 22
	User       string // may be empty on sftp and ssh: ~/.ssh/config, else the local user
	PrivateKey string // SSH key file; may start with ~/
	// TLSServerName is the name the FTPS certificate must be issued for when it is not Host.
	TLSServerName string
	VerifyTLS     bool
}

// Addr is host:port.
func (e Endpoint) Addr() string {
	port := e.Port
	if port == 0 && (e.Protocol == SFTP || e.Protocol == SSH) {
		port = 22
	}
	return net.JoinHostPort(e.Host, strconv.Itoa(port))
}

// SecretFunc returns a secret on demand, so nothing is asked unless the server needs it.
type SecretFunc func() (string, error)

// Options configure Dial.
type Options struct {
	Endpoint   Endpoint
	Password   SecretFunc
	Passphrase SecretFunc
	HostKeys   *HostKeys // SFTP and SSH
	Warn       func(string)
	// Timeout limits connecting; AuthTimeout the SSH login while an agent
	// may be waiting for the user to approve a signature.
	Timeout     time.Duration
	AuthTimeout time.Duration
	// IdleTimeout ends an FTP connection on which a call waits this long
	// without a byte coming or going; 0 means DefaultIdleTimeout.
	IdleTimeout time.Duration
	// NetDial replaces the TCP dial of FTP control and data connections and
	// of the first SSH hop (tests inject network faults with it).
	NetDial func(ctx context.Context, network, addr string) (net.Conn, error)
	// SSHConfig is the ssh_config file (usually ~/.ssh/config); its folder
	// holds the default identity files. Empty uses neither.
	SSHConfig string
	// Getenv reads SSH_AUTH_SOCK, HOME and variables IdentityAgent names.
	Getenv func(string) string
	// AgentSigning is called with true before and false after each signature
	// the SSH agent makes, which may wait for the user to approve it.
	AgentSigning func(signing bool)
	// RootCAs overrides the system CA pool (tests).
	RootCAs *x509.CertPool
	// CertName is told a name the FTPS certificate is valid for, with a
	// trusted chain, when it is not issued for the host (tls_server_name).
	CertName func(name string)

	// Agent is the SSH agent socket of the target login; it overrides
	// SSH_AUTH_SOCK and IdentityAgent. Empty leaves them in charge.
	Agent string
	// Interactive lets keyboard-interactive questions other than the
	// password reach Answers, then Prompt (a second factor).
	Interactive bool
	Answers     []string
	// Prompt asks a person a keyboard-interactive question; nil when nobody can.
	Prompt func(host, question string, echo bool) (string, error)
	// Jumps are the hosts logged in to before the target, first to last.
	// When set they replace the ProxyJump of the ssh config.
	Jumps []Jump
}

// Jump is one jump host with its own credentials. ~/.ssh/config still
// applies to Host (HostName, identity files, known hosts).
type Jump struct {
	Host        string
	Port        int    // 0: ssh config, else 22
	User        string // "": ssh config, else the local user
	PrivateKey  string // local key file
	Password    SecretFunc
	Passphrase  SecretFunc
	Agent       string
	Interactive bool
	Answers     []string
}

// DefaultIdleTimeout is how long an FTP call may wait without traffic.
const DefaultIdleTimeout = 60 * time.Second

// Dial connects and logs in.
func Dial(ctx context.Context, o Options) (Client, error) {
	if o.Timeout == 0 {
		o.Timeout = 20 * time.Second
	}
	if o.IdleTimeout == 0 {
		o.IdleTimeout = DefaultIdleTimeout
	}
	if o.NetDial == nil {
		o.NetDial = func(ctx context.Context, network, addr string) (net.Conn, error) {
			d := net.Dialer{Timeout: o.Timeout}
			return d.DialContext(ctx, network, addr)
		}
	}
	if o.AuthTimeout == 0 {
		o.AuthTimeout = 90 * time.Second
	}
	if o.Warn == nil {
		o.Warn = func(string) {}
	}
	switch o.Endpoint.Protocol {
	case SFTP:
		return dialSFTP(ctx, o)
	case SSH:
		return dialShell(ctx, o)
	case FTP, FTPS, FTPSImplicit:
		return dialFTP(ctx, o)
	default:
		return nil, fmt.Errorf("unsupported protocol %q", o.Endpoint.Protocol)
	}
}

// Join maps a slash-separated path below the remote root. An absolute rel
// (a file outside the root, e.g. from hoist edit) is kept as it is.
func Join(root, rel string) string {
	if root == "" || strings.HasPrefix(rel, "/") {
		return path.Clean(rel)
	}
	return path.Join(root, rel)
}

// Rel returns p relative to root, or false when p lies outside it.
func Rel(root, p string) (string, bool) {
	root, p = path.Clean(root), path.Clean(p)
	if root == "." || root == "" {
		if strings.HasPrefix(p, "/") || p == "." {
			return "", false
		}
		return p, true
	}
	if root == "/" {
		if p == "/" || !strings.HasPrefix(p, "/") {
			return "", false
		}
		return p[1:], true
	}
	if !strings.HasPrefix(p, root+"/") {
		return "", false
	}
	return strings.TrimPrefix(p, root+"/"), true
}

// Walk calls fn for every entry below dir, depth first. Symlinked
// directories are reported but not entered.
func Walk(ctx context.Context, c Client, dir string, fn func(Entry) error) error {
	entries, err := c.List(ctx, dir)
	if err != nil {
		return fmt.Errorf("list %s: %w", dir, err)
	}
	for _, e := range entries {
		if err := fn(e); err != nil {
			if errors.Is(err, ErrSkipDir) {
				continue
			}
			return err
		}
		if e.IsDir && !e.IsLink {
			if err := Walk(ctx, c, e.Path, fn); err != nil {
				return err
			}
		}
	}
	return nil
}

// ErrSkipDir returned from a Walk callback skips that directory.
var ErrSkipDir = errors.New("skip directory")

// countingReader reports progress to a callback.
type countingReader struct {
	r  io.Reader
	fn func(int64)
}

// WithProgress wraps r so fn receives the size of every chunk read.
func WithProgress(r io.Reader, fn func(n int64)) io.Reader {
	if fn == nil {
		return r
	}
	return &countingReader{r: r, fn: fn}
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	if n > 0 {
		c.fn(int64(n))
	}
	return n, err
}

// Home returns the login directory when the client knows it, else "/".
func Home(c Client) string {
	if h, ok := c.(interface{ Home() string }); ok {
		if d := h.Home(); d != "" {
			return d
		}
	}
	return "/"
}
