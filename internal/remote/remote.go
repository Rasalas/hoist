// Package remote talks to FTP, FTPS and SFTP servers.
package remote

import (
	"context"
	"crypto/rand"
	"crypto/x509"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"path"
	"regexp"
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
}

// Client is a connected session. Implementations are not safe for concurrent use.
type Client interface {
	List(ctx context.Context, dir string) ([]Entry, error)
	// Stat describes one file; a missing file yields an error matching fs.ErrNotExist.
	Stat(ctx context.Context, p string) (Entry, error)
	MkdirAll(ctx context.Context, dir string) error
	// Upload writes r to remotePath. With temp set it writes a temporary file
	// next to it and renames it into place.
	Upload(ctx context.Context, r io.Reader, remotePath string, temp bool) error
	// Download copies up to limit bytes (0 = all) of remotePath to w.
	Download(ctx context.Context, remotePath string, w io.Writer, limit int64) error
	Remove(ctx context.Context, remotePath string) error
	// Rename moves from to to, replacing an existing file at to.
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
)

// Endpoint is where and as whom to log in. Port is the effective port.
type Endpoint struct {
	Protocol   string
	Host       string
	Port       int
	User       string
	PrivateKey string // SFTP key file; may start with ~/
	// TLSServerName is the name the FTPS certificate must be issued for when it is not Host.
	TLSServerName string
	VerifyTLS     bool
}

// Addr is host:port.
func (e Endpoint) Addr() string { return net.JoinHostPort(e.Host, strconv.Itoa(e.Port)) }

// SecretFunc returns a secret on demand, so nothing is asked unless the server needs it.
type SecretFunc func() (string, error)

// Options configure Dial.
type Options struct {
	Endpoint   Endpoint
	Password   SecretFunc
	Passphrase SecretFunc
	HostKeys   *HostKeys // SFTP only
	Warn       func(string)
	Timeout    time.Duration
	// RootCAs overrides the system CA pool (tests).
	RootCAs *x509.CertPool
}

// Dial connects and logs in.
func Dial(ctx context.Context, o Options) (Client, error) {
	if o.Timeout == 0 {
		o.Timeout = 20 * time.Second
	}
	if o.Warn == nil {
		o.Warn = func(string) {}
	}
	switch o.Endpoint.Protocol {
	case SFTP:
		return dialSFTP(ctx, o)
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
	if !strings.HasPrefix(p, root+"/") {
		return "", false
	}
	return strings.TrimPrefix(p, root+"/"), true
}

func tempName(remotePath string) string { return TempName(remotePath, NewRunID()) }

// NewRunID returns a random id shared by the temp files of one run.
func NewRunID() string {
	var b [4]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

// TempName is the hidden name a file is uploaded to before it is renamed into place.
func TempName(remotePath, runID string) string {
	dir, base := path.Split(remotePath)
	return dir + "." + base + ".hoist-" + runID + ".tmp"
}

var leftoverRE = regexp.MustCompile(`^\..+\.hoist-[0-9a-f]+\.tmp(\.bak)?$`)

// IsLeftover reports whether name is a temp or backup file of an interrupted hoist run.
func IsLeftover(name string) bool { return leftoverRE.MatchString(name) }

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

// replace renames tmp to final. Servers that refuse to rename over an existing
// file get the old file moved aside first and restored if the swap fails.
func replace(rename func(from, to string) error, remove func(string) error, tmp, final string) error {
	err := rename(tmp, final)
	if err == nil {
		return nil
	}
	bak := tempName(final) + ".bak"
	if rename(final, bak) != nil {
		_ = remove(tmp)
		return fmt.Errorf("rename %s into place: %w", path.Base(tmp), err)
	}
	if err := rename(tmp, final); err != nil {
		_ = rename(bak, final)
		_ = remove(tmp)
		return fmt.Errorf("rename %s into place: %w", path.Base(tmp), err)
	}
	_ = remove(bak)
	return nil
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
