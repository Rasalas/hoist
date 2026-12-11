package remote

import (
	"bytes"
	"fmt"
	"net"
	"os"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/kevinburke/ssh_config"
)

// sshHost is one machine to log in to, after ~/.ssh/config is applied.
type sshHost struct {
	alias          string // the name as configured; the ssh_config lookup key
	hostname       string
	port           int
	user           string
	identityFiles  []string
	identitiesOnly bool
	agent          string // socket path; "" means no agent
	agentSet       bool   // IdentityAgent named it, so a dead socket is worth a warning
	jumps          []string
	knownHosts     []string
	aliveInterval  time.Duration
	aliveCountMax  int
}

func (h sshHost) addr() string { return net.JoinHostPort(h.hostname, strconv.Itoa(h.port)) }

// sshConfig is the parsed ~/.ssh/config. c is nil when the file is missing
// or unreadable; dir still names the folder with default identity files.
type sshConfig struct {
	c      *ssh_config.Config
	dir    string
	getenv func(string) string
}

// loadSSHConfig reads path. An empty path turns ssh_config and default
// identity files off (tests); a file hoist cannot parse is skipped with a warning.
func loadSSHConfig(path string, getenv func(string) string, warn func(string)) *sshConfig {
	s := &sshConfig{getenv: getenv}
	if path == "" {
		return s
	}
	s.dir = filepath.Dir(path)
	data, err := os.ReadFile(path)
	if err != nil {
		if !os.IsNotExist(err) {
			warn(fmt.Sprintf("ignoring %s: %v", path, err))
		}
		return s
	}
	c, err := ssh_config.DecodeBytes(data)
	if err != nil {
		warn(fmt.Sprintf("ignoring %s: %v", path, err))
		return s
	}
	s.c = c
	return s
}

func (s *sshConfig) get(alias, key string) string {
	if s.c == nil {
		return ""
	}
	v, _ := s.c.Get(alias, key)
	return strings.TrimSpace(v)
}

func (s *sshConfig) all(alias, key string) []string {
	if s.c == nil {
		return nil
	}
	v, _ := s.c.GetAll(alias, key)
	return v
}

func (s *sshConfig) home() string {
	if h := s.getenv("HOME"); h != "" {
		return h
	}
	h, _ := os.UserHomeDir()
	return h
}

// resolve applies ~/.ssh/config to alias. Explicit port and user win.
func (s *sshConfig) resolve(alias string, port int, usr string) (sshHost, error) {
	h := sshHost{alias: alias, hostname: alias, port: port, user: usr}
	if v := s.get(alias, "ProxyCommand"); v != "" && !strings.EqualFold(v, "none") {
		return h, fmt.Errorf("~/.ssh/config sets ProxyCommand for %s, which hoist does not run; use ProxyJump", alias)
	}
	if v := s.get(alias, "HostName"); v != "" {
		h.hostname = s.expand(v, h)
	}
	if h.port == 0 {
		if v := s.get(alias, "Port"); v != "" {
			p, err := strconv.Atoi(v)
			if err != nil || p <= 0 || p > 65535 {
				return h, fmt.Errorf("~/.ssh/config: bad Port %q for %s", v, alias)
			}
			h.port = p
		}
	}
	if h.port == 0 {
		h.port = 22
	}
	if h.user == "" {
		h.user = s.get(alias, "User")
	}
	if h.user == "" {
		if u, err := user.Current(); err == nil {
			h.user = u.Username
		}
	}
	for _, f := range s.all(alias, "IdentityFile") {
		if !strings.EqualFold(f, "none") {
			h.identityFiles = append(h.identityFiles, s.expand(f, h))
		}
	}
	if len(h.identityFiles) == 0 && s.dir != "" {
		for _, n := range []string{"id_ed25519", "id_ecdsa", "id_rsa"} {
			h.identityFiles = append(h.identityFiles, filepath.Join(s.dir, n))
		}
	}
	h.identitiesOnly = strings.EqualFold(s.get(alias, "IdentitiesOnly"), "yes")
	h.agent = s.getenv("SSH_AUTH_SOCK")
	switch v := s.get(alias, "IdentityAgent"); {
	case v == "":
	case strings.EqualFold(v, "none"):
		h.agent = ""
	case v == "SSH_AUTH_SOCK":
	case strings.HasPrefix(v, "$"):
		h.agent, h.agentSet = s.getenv(strings.Trim(v[1:], "{}")), true
	default:
		h.agent, h.agentSet = s.expand(v, h), true
	}
	if v := s.get(alias, "ProxyJump"); v != "" && !strings.EqualFold(v, "none") {
		for _, j := range strings.Split(v, ",") {
			if j = strings.TrimSpace(j); j != "" {
				h.jumps = append(h.jumps, j)
			}
		}
	}
	for _, v := range s.all(alias, "UserKnownHostsFile") {
		for _, f := range strings.Fields(v) {
			h.knownHosts = append(h.knownHosts, s.expand(f, h))
		}
	}
	if v := s.get(alias, "ServerAliveInterval"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			h.aliveInterval = time.Duration(n) * time.Second
		}
	}
	h.aliveCountMax = 3
	if v := s.get(alias, "ServerAliveCountMax"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			h.aliveCountMax = n
		}
	}
	return h, nil
}

// setAgent makes agent (a socket path, ~ and tokens expanded) the agent of h.
func (s *sshConfig) setAgent(h *sshHost, agent string) {
	if agent != "" {
		h.agent, h.agentSet = s.expand(agent, *h), true
	}
}

// jump resolves one ProxyJump entry, [user@]host[:port], through ~/.ssh/config.
func (s *sshConfig) jump(spec string) (sshHost, error) {
	usr, hostport := "", strings.TrimPrefix(spec, "ssh://")
	if i := strings.LastIndex(hostport, "@"); i >= 0 {
		usr, hostport = hostport[:i], hostport[i+1:]
	}
	host, port := hostport, 0
	if h, p, err := net.SplitHostPort(hostport); err == nil {
		n, err := strconv.Atoi(p)
		if err != nil {
			return sshHost{}, fmt.Errorf("ProxyJump %q: bad port", spec)
		}
		host, port = h, n
	}
	if host == "" {
		return sshHost{}, fmt.Errorf("ProxyJump %q: missing host", spec)
	}
	h, err := s.resolve(host, port, usr)
	h.jumps = nil // the chain is the target's ProxyJump list
	return h, err
}

// expand replaces ~ and the ssh_config tokens %%, %d, %h, %n, %p, %r and %u.
func (s *sshConfig) expand(v string, h sshHost) string {
	if v == "~" || strings.HasPrefix(v, "~/") {
		v = s.home() + v[1:]
	}
	if !strings.Contains(v, "%") {
		return v
	}
	var b bytes.Buffer
	for i := 0; i < len(v); i++ {
		if v[i] != '%' || i+1 == len(v) {
			b.WriteByte(v[i])
			continue
		}
		i++
		switch v[i] {
		case '%':
			b.WriteByte('%')
		case 'd':
			b.WriteString(s.home())
		case 'h':
			b.WriteString(h.hostname)
		case 'n':
			b.WriteString(h.alias)
		case 'p':
			b.WriteString(strconv.Itoa(h.port))
		case 'r':
			b.WriteString(h.user)
		case 'u':
			if u, err := user.Current(); err == nil {
				b.WriteString(u.Username)
			}
		default:
			b.WriteByte('%')
			b.WriteByte(v[i])
		}
	}
	return b.String()
}
