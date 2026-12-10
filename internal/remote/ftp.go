package remote

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/textproto"
	"path"
	"strings"
	"sync"
	"time"

	"github.com/rasalas/hoist/internal/ftp"
)

type ftpClient struct {
	mu        sync.Mutex
	conn      *ftp.ServerConn
	home      string // login directory; listings CWD into a folder and back
	security  string
	plaintext bool
	made      map[string]bool
	lister    lister
	host      string
	warn      func(string)
	warned    bool
}

type tlsMode int

const (
	tlsNone tlsMode = iota
	tlsExplicit
	tlsImplicit
)

func dialFTP(ctx context.Context, o Options) (Client, error) {
	t := o.Endpoint
	addr := t.Addr()
	verify := t.VerifyTLS

	var (
		conn     *ftp.ServerConn
		err      error
		security string
		plain    bool
	)
	switch t.Protocol {
	case FTPSImplicit:
		conn, err = ftpConnect(ctx, addr, o, tlsImplicit, verify)
		security = tlsLabel("implicit TLS", verify)
	case FTPS:
		conn, err = ftpConnect(ctx, addr, o, tlsExplicit, verify)
		security = tlsLabel("explicit TLS", verify)
	default:
		// Plain "ftp" in the config: try TLS anyway, then degrade with a warning.
		conn, err = ftpConnect(ctx, addr, o, tlsExplicit, verify)
		security = tlsLabel("explicit TLS", verify)
		if err != nil && verify && isCertError(err) {
			o.Warn(certProblem(t, err) + "; continuing with an unverified TLS connection")
			conn, err = ftpConnect(ctx, addr, o, tlsExplicit, false)
			security = tlsLabel("explicit TLS", false)
		}
		if err != nil && isTLSRefused(err) {
			o.Warn(fmt.Sprintf("%s does not support TLS; falling back to plaintext FTP. Password and files travel unencrypted.", t.Host))
			conn, err = ftpConnect(ctx, addr, o, tlsNone, false)
			security, plain = "FTP (plaintext)", true
		}
	}
	if err != nil && isCertError(err) {
		return nil, fmt.Errorf("%s: %w", certProblem(t, err), err)
	}
	if err != nil {
		return nil, err
	}

	pw := ""
	if o.Password != nil {
		if pw, err = o.Password(); err != nil {
			_ = conn.Quit()
			return nil, err
		}
	}
	if err := conn.Login(t.User, pw); err != nil {
		_ = conn.Quit()
		return nil, &AuthError{Err: err}
	}
	home, _ := conn.CurrentDir()
	return &ftpClient{conn: conn, home: home, security: security, plaintext: plain, made: map[string]bool{},
		lister: lister{mlsd: conn.HasFeature("MLST")}, host: t.Host, warn: o.Warn}, nil
}

// AuthError means the server rejected the credentials.
type AuthError struct{ Err error }

func (e *AuthError) Error() string { return "login failed: " + e.Err.Error() }
func (e *AuthError) Unwrap() error { return e.Err }

func tlsLabel(kind string, verified bool) string {
	if verified {
		return "FTP over " + kind + " (verified)"
	}
	return "FTP over " + kind + " (certificate not verified)"
}

func ftpConnect(ctx context.Context, addr string, o Options, mode tlsMode, verify bool) (*ftp.ServerConn, error) {
	opts := []ftp.DialOption{ftp.DialWithContext(ctx), ftp.DialWithTimeout(o.Timeout)}
	if mode != tlsNone {
		cfg := &tls.Config{
			ServerName:         serverName(o.Endpoint),
			InsecureSkipVerify: !verify, //nolint:gosec // only when the user disabled verification or after a warning
			MinVersion:         tls.VersionTLS12,
			// Many servers (ProFTPD, vsftpd) require the data channel to resume the control session.
			ClientSessionCache: tls.NewLRUClientSessionCache(8),
			RootCAs:            o.RootCAs,
		}
		if mode == tlsImplicit {
			opts = append(opts, ftp.DialWithTLS(cfg))
		} else {
			opts = append(opts, ftp.DialWithExplicitTLS(cfg))
		}
	}
	conn, err := ftp.Dial(addr, opts...)
	if err != nil {
		return nil, err
	}
	if mode == tlsExplicit {
		// The TLS handshake is lazy; force it before any credentials are sent.
		// Any FTP reply (servers may answer 530 before login) means TLS is up.
		var te *textproto.Error
		if err := conn.NoOp(); err != nil && !errors.As(err, &te) {
			_ = conn.Quit()
			return nil, err
		}
	}
	return conn, nil
}

func isCertError(err error) bool {
	var cv *tls.CertificateVerificationError
	return errors.As(err, &cv)
}

// serverName is the name the certificate must be issued for: tls_server_name
// when set (connecting by IP to a host whose certificate names the provider),
// otherwise the host.
func serverName(t Endpoint) string {
	if t.TLSServerName != "" {
		return t.TLSServerName
	}
	return t.Host
}

// certProblem explains a failed certificate check. When the certificate is
// issued for other names it lists them and points at tls_server_name.
func certProblem(t Endpoint, err error) string {
	var cv *tls.CertificateVerificationError
	if !errors.As(err, &cv) || len(cv.UnverifiedCertificates) == 0 {
		return t.Host + ": TLS certificate not valid (" + err.Error() + ")"
	}
	name := serverName(t)
	leaf := cv.UnverifiedCertificates[0]
	names := leaf.DNSNames
	if len(names) == 0 && leaf.Subject.CommonName != "" {
		names = []string{leaf.Subject.CommonName}
	}
	if len(names) == 0 || leaf.VerifyHostname(name) == nil {
		return t.Host + ": TLS certificate not trusted (" + cv.Err.Error() + ")"
	}
	shown, more := names, ""
	if len(shown) > 3 {
		shown, more = shown[:3], fmt.Sprintf(" and %d more", len(names)-3)
	}
	msg := fmt.Sprintf("%s: the TLS certificate is issued for %s%s, not for %s", t.Host, strings.Join(shown, ", "), more, name)
	if t.TLSServerName != "" {
		return msg
	}
	for _, n := range names {
		if !strings.HasPrefix(n, "*") {
			return msg + fmt.Sprintf(`; set tls_server_name = %q in the target to verify it against that name`, n)
		}
	}
	return msg + "; set tls_server_name to a name the certificate covers to verify it"
}

// isTLSRefused reports whether the server rejected AUTH TLS.
func isTLSRefused(err error) bool {
	var te *textproto.Error
	return errors.As(err, &te) && te.Code >= 500
}

func (c *ftpClient) Security() string { return c.security }

// Home is the login directory.
func (c *ftpClient) Home() string    { return c.home }
func (c *ftpClient) Plaintext() bool { return c.plaintext }

func (c *ftpClient) List(ctx context.Context, dir string) ([]Entry, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if dir == "" {
		dir = "."
	}
	items, err := c.listDir(dir)
	if err != nil {
		return nil, err
	}
	if c.lister.method == methodList && !c.warned {
		c.warned = true
		c.warn(c.host + " hides dotfiles from directory listings: files such as .htaccess are missing from listings, snapshots and verify --extra")
	}
	for i := range items {
		// Some LIST implementations return full paths.
		items[i].Name = path.Base(items[i].Name)
		items[i].Path = path.Join(dir, items[i].Name)
	}
	return items, nil
}

// ListMethod reports the listing command the connection settled on.
func (c *ftpClient) ListMethod() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.lister.method.String()
}

// listDir lists inside dir: servers split "LIST -a <path>" at spaces, and
// many treat a missing folder as an empty one.
func (c *ftpClient) listDir(dir string) ([]Entry, error) {
	now := time.Now()
	run := func(cmd string) ([]Entry, error) {
		lines, err := c.conn.ListLines(cmd)
		return parseListing(cmd, lines, now), err
	}
	if c.home == "" {
		// No PWD: name the folder in the command and hope it has no spaces.
		run = func(cmd string) ([]Entry, error) {
			lines, err := c.conn.ListLines(cmd + " " + dir)
			return parseListing(cmd, lines, now), err
		}
		return c.lister.list(run)
	}
	if err := c.conn.ChangeDir(dir); err != nil {
		var te *textproto.Error
		if errors.As(err, &te) && te.Code == ftp.StatusFileUnavailable {
			return nil, &fs.PathError{Op: "list", Path: dir, Err: fs.ErrNotExist}
		}
		return nil, err
	}
	items, err := c.lister.list(run)
	if cerr := c.conn.ChangeDir(c.home); cerr != nil && err == nil {
		err = fmt.Errorf("return to %s: %w", c.home, cerr)
	}
	return items, err
}

func (c *ftpClient) Stat(ctx context.Context, p string) (Entry, error) {
	if err := ctx.Err(); err != nil {
		return Entry{}, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	e, err := c.conn.GetEntry(p)
	if err == nil {
		return Entry{Name: path.Base(p), Path: p, Size: int64(e.Size), ModTime: e.Time, IsDir: e.Type == ftp.EntryTypeFolder, IsLink: e.Type == ftp.EntryTypeLink}, nil
	}
	var te *textproto.Error
	if errors.As(err, &te) && te.Code == ftp.StatusNotImplemented {
		// No MLST: SIZE answers for regular files only, CWD tells folders apart.
		var n int64
		if n, err = c.conn.FileSize(p); err == nil {
			return Entry{Name: path.Base(p), Path: p, Size: n}, nil
		}
		if errors.As(err, &te) && te.Code == ftp.StatusFileUnavailable && c.home != "" && c.conn.ChangeDir(p) == nil {
			if cerr := c.conn.ChangeDir(c.home); cerr != nil {
				return Entry{}, fmt.Errorf("return to %s: %w", c.home, cerr)
			}
			return Entry{Name: path.Base(p), Path: p, IsDir: true}, nil
		}
	}
	if errors.As(err, &te) && te.Code == ftp.StatusFileUnavailable {
		return Entry{}, &fs.PathError{Op: "stat", Path: p, Err: fs.ErrNotExist}
	}
	return Entry{}, err
}

func (c *ftpClient) MkdirAll(ctx context.Context, dir string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	dir = path.Clean(dir)
	if dir == "." || dir == "/" || c.made[dir] {
		return nil
	}
	parts := strings.Split(strings.TrimPrefix(dir, "/"), "/")
	cur := ""
	if strings.HasPrefix(dir, "/") {
		cur = "/"
	}
	for _, p := range parts {
		cur = path.Join(cur, p)
		if c.made[cur] {
			continue
		}
		// MKD fails for existing directories; a missing one surfaces on upload.
		_ = c.conn.MakeDir(cur)
		c.made[cur] = true
	}
	return nil
}

func (c *ftpClient) Upload(ctx context.Context, r io.Reader, remotePath string, temp bool) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if !temp {
		return c.conn.Stor(remotePath, r)
	}
	tmp := tempName(remotePath)
	if err := c.conn.Stor(tmp, r); err != nil {
		_ = c.conn.Delete(tmp)
		return err
	}
	return replace(c.conn.Rename, c.conn.Delete, tmp, remotePath)
}

func (c *ftpClient) Download(ctx context.Context, remotePath string, w io.Writer, limit int64) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	resp, err := c.conn.Retr(remotePath)
	if err != nil {
		return err
	}
	if limit > 0 {
		_, err = io.CopyN(w, resp, limit)
		if errors.Is(err, io.EOF) {
			err = nil
		}
		// Closing early aborts the transfer; the server may answer 426.
		_ = resp.Close()
		return err
	}
	if _, err := io.Copy(w, resp); err != nil {
		_ = resp.Close()
		return err
	}
	return resp.Close()
}

func (c *ftpClient) Remove(ctx context.Context, remotePath string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	err := c.conn.Delete(remotePath)
	var te *textproto.Error
	if errors.As(err, &te) && te.Code == ftp.StatusFileUnavailable {
		// vsftpd answers "Delete operation failed." either way; ask again.
		if missingFile(te.Msg) || c.missing(remotePath) {
			return &fs.PathError{Op: "delete", Path: remotePath, Err: fs.ErrNotExist}
		}
	}
	return err
}

// missing reports whether the server confirms that p does not exist.
func (c *ftpClient) missing(p string) bool {
	if _, err := c.conn.GetEntry(p); err == nil {
		return false
	}
	_, err := c.conn.FileSize(p)
	var te *textproto.Error
	if err == nil || !errors.As(err, &te) || te.Code != ftp.StatusFileUnavailable {
		return false
	}
	if c.home != "" && c.conn.ChangeDir(p) == nil {
		_ = c.conn.ChangeDir(c.home)
		return false
	}
	return true
}

// missingFile recognizes the usual "does not exist" texts of 550 replies.
func missingFile(msg string) bool {
	m := strings.ToLower(msg)
	return strings.Contains(m, "no such file") || strings.Contains(m, "not found") || strings.Contains(m, "does not exist")
}

func (c *ftpClient) Rename(ctx context.Context, from, to string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return replace(c.conn.Rename, c.conn.Delete, from, to)
}

func (c *ftpClient) RemoveDir(ctx context.Context, dir string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.made, path.Clean(dir))
	return c.conn.RemoveDir(dir)
}

func (c *ftpClient) Close() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.conn.Quit()
}
