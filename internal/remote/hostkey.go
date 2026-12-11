package remote

import (
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"

	"github.com/rasalas/hoist/internal/private"
)

// HostKeyQuestion is shown to the user for an unknown SFTP host key.
type HostKeyQuestion struct {
	Host        string
	Algorithm   string
	Fingerprint string // SHA256:...
}

// HostKeys verifies SFTP host keys against known_hosts files.
type HostKeys struct {
	Files  []string // read-only sources, e.g. ~/.ssh/known_hosts
	SaveTo string   // hoist's own known_hosts; also read
	// Confirm decides on an unknown key. Nil rejects unknown keys.
	Confirm  func(HostKeyQuestion) (bool, error)
	TrustNew bool // accept and save unknown keys without asking
}

// DefaultHostKeys reads ~/.ssh/known_hosts and saves to ~/.config/hoist/known_hosts.
// $HOIST_KNOWN_HOSTS replaces both with a single file.
func DefaultHostKeys() *HostKeys { return HostKeysFrom(os.LookupEnv) }

// HostKeysFrom is DefaultHostKeys with the environment read through env.
func HostKeysFrom(env func(string) (string, bool)) *HostKeys {
	if f, _ := env("HOIST_KNOWN_HOSTS"); f != "" {
		return &HostKeys{SaveTo: f}
	}
	home, _ := os.UserHomeDir()
	return &HostKeys{
		Files:  []string{filepath.Join(home, ".ssh", "known_hosts")},
		SaveTo: filepath.Join(home, ".config", "hoist", "known_hosts"),
	}
}

// HostKeyChangedError means the server presented a different key than recorded.
type HostKeyChangedError struct {
	Host        string
	Fingerprint string
	File        string
	Line        int
}

func (e *HostKeyChangedError) Error() string {
	return fmt.Sprintf("host key for %s CHANGED (now %s); possible man-in-the-middle. "+
		"If the server was reinstalled, remove the old entry at %s:%d and try again", e.Host, e.Fingerprint, e.File, e.Line)
}

// Callback returns the verification callback and the key algorithms to prefer
// for addr, so a server with several keys offers the one we already know.
func (h *HostKeys) Callback(addr string) (ssh.HostKeyCallback, []string, error) {
	var files []string
	for _, f := range append(append([]string{}, h.Files...), h.SaveTo) {
		if f == "" {
			continue
		}
		if _, err := os.Stat(f); err == nil {
			files = append(files, f)
		}
	}
	var known ssh.HostKeyCallback
	if len(files) > 0 {
		var err error
		if known, err = knownhosts.New(files...); err != nil {
			return nil, nil, fmt.Errorf("known_hosts: %w", err)
		}
	}
	algos := knownAlgorithms(known, addr)

	cb := func(hostname string, remote net.Addr, key ssh.PublicKey) error {
		if known != nil {
			err := known(hostname, remote, key)
			if err == nil {
				return nil
			}
			var ke *knownhosts.KeyError
			if !errors.As(err, &ke) {
				return err
			}
			if len(ke.Want) > 0 {
				return &HostKeyChangedError{Host: hostname, Fingerprint: ssh.FingerprintSHA256(key), File: ke.Want[0].Filename, Line: ke.Want[0].Line}
			}
		}
		q := HostKeyQuestion{Host: hostname, Algorithm: key.Type(), Fingerprint: ssh.FingerprintSHA256(key)}
		ok := h.TrustNew
		if !ok && h.Confirm != nil {
			var err error
			if ok, err = h.Confirm(q); err != nil {
				return err
			}
		}
		if !ok {
			return fmt.Errorf("unknown host key for %s (%s %s); rerun interactively or with --trust-host-key", hostname, q.Algorithm, q.Fingerprint)
		}
		return h.save(hostname, remote, key)
	}
	return cb, algos, nil
}

func (h *HostKeys) save(hostname string, remote net.Addr, key ssh.PublicKey) error {
	if h.SaveTo == "" {
		return nil
	}
	if err := private.MkdirAll(filepath.Dir(h.SaveTo)); err != nil {
		return err
	}
	f, err := private.OpenFile(h.SaveTo, os.O_APPEND|os.O_CREATE|os.O_WRONLY)
	if err != nil {
		return err
	}
	defer f.Close()
	addrs := []string{knownhosts.Normalize(hostname)}
	if remote != nil && knownhosts.Normalize(remote.String()) != addrs[0] {
		addrs = append(addrs, knownhosts.Normalize(remote.String()))
	}
	_, err = fmt.Fprintln(f, knownhosts.Line(addrs, key))
	return err
}

// knownAlgorithms probes the callback with a throwaway key to learn which key
// types are recorded for addr.
func knownAlgorithms(cb ssh.HostKeyCallback, addr string) []string {
	if cb == nil {
		return nil
	}
	err := cb(addr, &net.TCPAddr{IP: net.IPv4zero}, probeKey{})
	var ke *knownhosts.KeyError
	if !errors.As(err, &ke) {
		return nil
	}
	var out []string
	seen := map[string]bool{}
	for _, k := range ke.Want {
		for _, a := range algorithmsFor(k.Key.Type()) {
			if !seen[a] {
				seen[a] = true
				out = append(out, a)
			}
		}
	}
	return out
}

func algorithmsFor(keyType string) []string {
	if keyType == ssh.KeyAlgoRSA {
		return []string{ssh.KeyAlgoRSASHA512, ssh.KeyAlgoRSASHA256, ssh.KeyAlgoRSA}
	}
	return []string{keyType}
}

type probeKey struct{}

func (probeKey) Type() string                        { return "hoist-probe" }
func (probeKey) Marshal() []byte                     { return []byte("hoist-probe") }
func (probeKey) Verify([]byte, *ssh.Signature) error { return errors.New("probe") }
