// Package remote talks to FTP, FTPS and SFTP servers.
package remote

import (
	"context"
	"crypto/rand"
	"crypto/x509"
	"encoding/hex"
	"fmt"
	"io"
	"io/fs"
	"path"
	"strings"
	"time"

	"github.com/rasalas/hoist/internal/config"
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
	List(dir string) ([]Entry, error)
	MkdirAll(dir string) error
	// Upload writes r to remotePath. With temp set it writes a temporary file
	// next to it and renames it into place.
	Upload(r io.Reader, remotePath string, temp bool) error
	// Download copies up to limit bytes (0 = all) of remotePath to w.
	Download(remotePath string, w io.Writer, limit int64) error
	Remove(remotePath string) error
	Close() error
	// Security describes the transport, e.g. "SFTP" or "FTP over TLS (verified)".
	Security() string
	// Plaintext reports whether credentials and data travel unencrypted.
	Plaintext() bool
}

// SecretFunc returns a secret on demand, so nothing is asked unless the server needs it.
type SecretFunc func() (string, error)

// Options configure Dial.
type Options struct {
	Target     *config.Target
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
	switch o.Target.Protocol {
	case config.SFTP:
		return dialSFTP(ctx, o)
	case config.FTP, config.FTPS, config.FTPSImplicit:
		return dialFTP(ctx, o)
	default:
		return nil, fmt.Errorf("unsupported protocol %q", o.Target.Protocol)
	}
}

// Join maps a slash-separated path below the remote root.
func Join(root, rel string) string {
	if root == "" {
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

func tempName(remotePath string) string {
	var b [4]byte
	_, _ = rand.Read(b[:])
	dir, base := path.Split(remotePath)
	return dir + "." + base + ".hoist-" + hex.EncodeToString(b[:]) + ".tmp"
}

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
