package remote

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync"

	"github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"
)

type sftpClient struct {
	mu   sync.Mutex
	ssh  *ssh.Client
	sftp *sftp.Client
}

func dialSFTP(ctx context.Context, o Options) (Client, error) {
	t := o.Endpoint
	addr := t.Addr()

	var auths []ssh.AuthMethod
	if t.PrivateKey != "" {
		signer, err := loadKey(t.PrivateKey, o.Passphrase)
		if err != nil {
			return nil, err
		}
		auths = append(auths, ssh.PublicKeys(signer))
	}
	if o.Password != nil {
		// Ask for the password only if the server gets that far.
		var once sync.Once
		var pw string
		var pwErr error
		get := func() (string, error) {
			once.Do(func() { pw, pwErr = o.Password() })
			return pw, pwErr
		}
		auths = append(auths,
			ssh.PasswordCallback(get),
			ssh.KeyboardInteractive(func(_, _ string, questions []string, echos []bool) ([]string, error) {
				answers := make([]string, len(questions))
				for i, q := range questions {
					if echos[i] || !strings.Contains(strings.ToLower(q), "password") {
						return nil, fmt.Errorf("unsupported keyboard-interactive prompt %q", q)
					}
					p, err := get()
					if err != nil {
						return nil, err
					}
					answers[i] = p
				}
				return answers, nil
			}),
		)
	}

	hk := o.HostKeys
	if hk == nil {
		hk = &HostKeys{}
	}
	cb, algos, err := hk.Callback(addr)
	if err != nil {
		return nil, err
	}
	cfg := &ssh.ClientConfig{
		User:              t.User,
		Auth:              auths,
		HostKeyCallback:   cb,
		HostKeyAlgorithms: algos,
		Timeout:           o.Timeout,
	}

	d := net.Dialer{Timeout: o.Timeout}
	conn, err := d.DialContext(ctx, "tcp", addr)
	if err != nil {
		return nil, err
	}
	c, chans, reqs, err := ssh.NewClientConn(conn, addr, cfg)
	if err != nil {
		_ = conn.Close()
		if strings.Contains(err.Error(), "unable to authenticate") {
			return nil, &AuthError{Err: err}
		}
		return nil, err
	}
	sc := ssh.NewClient(c, chans, reqs)
	client, err := sftp.NewClient(sc, sftp.UseConcurrentWrites(true))
	if err != nil {
		_ = sc.Close()
		return nil, fmt.Errorf("start sftp subsystem: %w", err)
	}
	return &sftpClient{ssh: sc, sftp: client}, nil
}

func loadKey(p string, passphrase SecretFunc) (ssh.Signer, error) {
	p = expandHome(p)
	data, err := os.ReadFile(p)
	if err != nil {
		return nil, fmt.Errorf("private key: %w", err)
	}
	signer, err := ssh.ParsePrivateKey(data)
	var missing *ssh.PassphraseMissingError
	if errors.As(err, &missing) {
		if passphrase == nil {
			return nil, fmt.Errorf("private key %s is encrypted and no passphrase is available", p)
		}
		pp, perr := passphrase()
		if perr != nil {
			return nil, perr
		}
		signer, err = ssh.ParsePrivateKeyWithPassphrase(data, []byte(pp))
	}
	if err != nil {
		return nil, fmt.Errorf("private key %s: %w", p, err)
	}
	return signer, nil
}

func expandHome(p string) string {
	if p == "~" || strings.HasPrefix(p, "~/") {
		if home, err := os.UserHomeDir(); err == nil {
			return filepath.Join(home, p[1:])
		}
	}
	return p
}

func (c *sftpClient) Security() string { return "SFTP" }

// Home is the login directory.
func (c *sftpClient) Home() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	wd, _ := c.sftp.Getwd()
	return wd
}
func (c *sftpClient) Plaintext() bool { return false }

func (c *sftpClient) List(ctx context.Context, dir string) ([]Entry, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if dir == "" {
		dir = "."
	}
	infos, err := c.sftp.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	out := make([]Entry, 0, len(infos))
	for _, fi := range infos {
		e := Entry{
			Name:    fi.Name(),
			Path:    path.Join(dir, fi.Name()),
			Size:    fi.Size(),
			ModTime: fi.ModTime(),
			IsDir:   fi.IsDir(),
			IsLink:  fi.Mode()&os.ModeSymlink != 0,
			Mode:    fi.Mode(),
		}
		if e.IsLink {
			if st, err := c.sftp.Stat(e.Path); err == nil {
				e.IsDir = st.IsDir()
			}
		}
		out = append(out, e)
	}
	return out, nil
}

func (c *sftpClient) Stat(ctx context.Context, p string) (Entry, error) {
	if err := ctx.Err(); err != nil {
		return Entry{}, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	fi, err := c.sftp.Stat(p)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return Entry{}, &fs.PathError{Op: "stat", Path: p, Err: fs.ErrNotExist}
		}
		return Entry{}, err
	}
	return Entry{Name: path.Base(p), Path: p, Size: fi.Size(), ModTime: fi.ModTime(), IsDir: fi.IsDir(), Mode: fi.Mode()}, nil
}

func (c *sftpClient) MkdirAll(ctx context.Context, dir string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if dir == "" || dir == "." || dir == "/" {
		return nil
	}
	return c.sftp.MkdirAll(dir)
}

func (c *sftpClient) Upload(ctx context.Context, r io.Reader, remotePath string, temp bool) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	target := remotePath
	if temp {
		target = tempName(remotePath)
	}
	f, err := c.sftp.OpenFile(target, os.O_WRONLY|os.O_CREATE|os.O_TRUNC)
	if err != nil {
		return err
	}
	if _, err := f.ReadFrom(r); err != nil {
		_ = f.Close()
		if temp {
			_ = c.sftp.Remove(target)
		}
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if !temp {
		return nil
	}
	return c.rename(target, remotePath)
}

func (c *sftpClient) Rename(ctx context.Context, from, to string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.rename(from, to)
}

// rename keeps the permissions of the file being replaced.
func (c *sftpClient) rename(from, to string) error {
	if st, err := c.sftp.Stat(to); err == nil {
		_ = c.sftp.Chmod(from, st.Mode().Perm())
	}
	if err := c.sftp.PosixRename(from, to); err == nil {
		return nil
	}
	return replace(c.sftp.Rename, c.sftp.Remove, from, to)
}

func (c *sftpClient) RemoveDir(ctx context.Context, dir string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.sftp.RemoveDirectory(dir)
}

func (c *sftpClient) Download(ctx context.Context, remotePath string, w io.Writer, limit int64) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	f, err := c.sftp.Open(remotePath)
	if err != nil {
		return err
	}
	defer f.Close()
	if limit > 0 {
		_, err = io.CopyN(w, f, limit)
		if errors.Is(err, io.EOF) {
			err = nil
		}
		return err
	}
	_, err = f.WriteTo(w)
	return err
}

func (c *sftpClient) Remove(ctx context.Context, remotePath string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.sftp.Remove(remotePath)
}

func (c *sftpClient) Close() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	_ = c.sftp.Close()
	return c.ssh.Close()
}
