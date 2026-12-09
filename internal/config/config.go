// Package config loads hoist targets from hoist.toml or .vscode/sftp.json.
package config

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/BurntSushi/toml"
)

// FileName is hoist's own project config file.
const FileName = "hoist.toml"

// VSCodeFile is the VS Code SFTP extension config, relative to the project root.
var VSCodeFile = filepath.Join(".vscode", "sftp.json")

// Protocols hoist understands.
const (
	FTP          = "ftp"           // explicit TLS attempted first, plaintext fallback
	FTPS         = "ftps"          // explicit TLS required
	FTPSImplicit = "ftps-implicit" // implicit TLS, usually port 990
	SFTP         = "sftp"
)

// Environments. Anything not marked staging or dev is treated as live.
const (
	EnvLive    = "live"
	EnvStaging = "staging"
	EnvDev     = "dev"
)

// ErrNotFound means neither hoist.toml nor .vscode/sftp.json was found.
var ErrNotFound = errors.New("no hoist.toml or .vscode/sftp.json found")

// Target is one deploy destination.
type Target struct {
	Name        string   `toml:"-"`
	Env         string   `toml:"env,omitempty"`
	Protocol    string   `toml:"protocol"`
	Host        string   `toml:"host"`
	Port        int      `toml:"port,omitempty"`
	User        string   `toml:"user"`
	Password    string   `toml:"password,omitempty"` // secret reference, never plaintext
	PrivateKey  string   `toml:"private_key,omitempty"`
	Passphrase  string   `toml:"passphrase,omitempty"` // secret reference
	RemoteRoot  string   `toml:"remote_root"`
	LocalRoot   string   `toml:"local_root,omitempty"`
	Ignore      []string `toml:"ignore,omitempty"`
	IgnoreFile  string   `toml:"ignore_file,omitempty"`
	UseTempFile *bool    `toml:"use_temp_file,omitempty"`
	TLSVerify   *bool    `toml:"tls_verify,omitempty"`

	// Only set when read from sftp.json; never written back.
	PlainPassword   string `toml:"-"`
	PlainPassphrase string `toml:"-"`
	AskPassphrase   bool   `toml:"-"`
	DisplayName     string `toml:"-"`
}

// File is the on-disk shape of hoist.toml.
type File struct {
	Default string             `toml:"default,omitempty"`
	Targets map[string]*Target `toml:"targets"`
}

// Project is a loaded configuration.
type Project struct {
	Root     string // absolute directory holding the config
	Source   string // config path relative to Root
	Default  string
	Targets  []*Target
	Warnings []string
}

// IsLive reports whether the target needs the strict confirmation gate.
func (t *Target) IsLive() bool {
	return t.Env != EnvStaging && t.Env != EnvDev
}

// EffectivePort returns the configured port or the protocol default.
func (t *Target) EffectivePort() int {
	if t.Port != 0 {
		return t.Port
	}
	switch t.Protocol {
	case SFTP:
		return 22
	case FTPSImplicit:
		return 990
	default:
		return 21
	}
}

// TempFile reports whether uploads go through a temporary file and rename.
func (t *Target) TempFile() bool { return t.UseTempFile == nil || *t.UseTempFile }

// VerifyTLS reports whether FTPS certificates are verified.
func (t *Target) VerifyTLS() bool { return t.TLSVerify == nil || *t.TLSVerify }

// URL renders the target without credentials.
func (t *Target) URL() string {
	scheme := t.Protocol
	if scheme == FTPSImplicit {
		scheme = "ftps"
	}
	root := t.RemoteRoot
	if root != "" && !strings.HasPrefix(root, "/") {
		root = "/~/" + root
	}
	return fmt.Sprintf("%s://%s@%s:%d%s", scheme, t.User, t.Host, t.EffectivePort(), root)
}

// LocalDir returns the absolute local directory that maps to RemoteRoot.
func (t *Target) LocalDir(projectRoot string) string {
	if t.LocalRoot == "" {
		return projectRoot
	}
	if filepath.IsAbs(t.LocalRoot) {
		return filepath.Clean(t.LocalRoot)
	}
	return filepath.Join(projectRoot, t.LocalRoot)
}

// IsSecretRef reports whether s names a secret store instead of holding a secret.
func IsSecretRef(s string) bool {
	return strings.HasPrefix(s, "keychain:") || strings.HasPrefix(s, "pass://") || strings.HasPrefix(s, "env:")
}

// Validate checks a target for missing or contradictory settings.
func (t *Target) Validate() error {
	switch t.Protocol {
	case FTP, FTPS, FTPSImplicit, SFTP:
	case "":
		return fmt.Errorf("target %q: protocol is required (ftp, ftps, ftps-implicit or sftp)", t.Name)
	default:
		return fmt.Errorf("target %q: unknown protocol %q (want ftp, ftps, ftps-implicit or sftp)", t.Name, t.Protocol)
	}
	switch t.Env {
	case "", EnvLive, EnvStaging, EnvDev:
	default:
		return fmt.Errorf("target %q: unknown env %q (want live, staging or dev)", t.Name, t.Env)
	}
	if t.Host == "" {
		return fmt.Errorf("target %q: host is required", t.Name)
	}
	if t.User == "" {
		return fmt.Errorf("target %q: user is required", t.Name)
	}
	if t.Password != "" && !IsSecretRef(t.Password) {
		return fmt.Errorf("target %q: password must be a reference (keychain:, pass:// or env:), not a plaintext password", t.Name)
	}
	if t.Passphrase != "" && !IsSecretRef(t.Passphrase) {
		return fmt.Errorf("target %q: passphrase must be a reference (keychain:, pass:// or env:)", t.Name)
	}
	if t.PrivateKey != "" && t.Protocol != SFTP {
		return fmt.Errorf("target %q: private_key only applies to sftp", t.Name)
	}
	return nil
}

// ParseTOML decodes hoist.toml content.
func ParseTOML(data []byte) (*File, error) {
	var f File
	md, err := toml.Decode(string(data), &f)
	if err != nil {
		return nil, err
	}
	if und := md.Undecoded(); len(und) > 0 {
		keys := make([]string, len(und))
		for i, k := range und {
			keys[i] = k.String()
		}
		return nil, fmt.Errorf("unknown keys: %s", strings.Join(keys, ", "))
	}
	for name, t := range f.Targets {
		if t == nil {
			return nil, fmt.Errorf("target %q is empty", name)
		}
		t.Name = name
		t.Protocol = strings.ToLower(t.Protocol)
		if err := t.Validate(); err != nil {
			return nil, err
		}
	}
	if len(f.Targets) == 0 {
		return nil, errors.New("no [targets.<name>] defined")
	}
	if f.Default != "" && f.Targets[f.Default] == nil {
		return nil, fmt.Errorf("default target %q is not defined", f.Default)
	}
	return &f, nil
}

// Encode renders a File as TOML with a short header.
func Encode(f *File) ([]byte, error) {
	var buf bytes.Buffer
	buf.WriteString("# hoist deploy targets. See https://github.com/rasalas/hoist#configuration\n")
	buf.WriteString("# Passwords are references only: keychain:<service>/<account>, pass://<vault>/<item>/<field> or env:VAR.\n\n")
	enc := toml.NewEncoder(&buf)
	enc.Indent = ""
	if err := enc.Encode(f); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// Load finds and parses the config. With explicit set, only that file is read.
// Otherwise it searches dir and its parents for hoist.toml, then .vscode/sftp.json,
// stopping at the first directory that contains a .git entry.
func Load(dir, explicit string) (*Project, error) {
	if explicit != "" {
		abs, err := filepath.Abs(explicit)
		if err != nil {
			return nil, err
		}
		root := filepath.Dir(abs)
		if filepath.Base(root) == ".vscode" {
			root = filepath.Dir(root)
		}
		return loadFile(root, abs)
	}
	dir, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	for {
		for _, name := range []string{FileName, VSCodeFile} {
			p := filepath.Join(dir, name)
			if _, err := os.Stat(p); err == nil {
				return loadFile(dir, p)
			}
		}
		if _, err := os.Stat(filepath.Join(dir, ".git")); err == nil {
			break
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		dir = parent
	}
	return nil, ErrNotFound
}

func loadFile(root, path string) (*Project, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	rel, err := filepath.Rel(root, path)
	if err != nil {
		rel = path
	}
	p := &Project{Root: root, Source: rel}
	if filepath.Base(path) == "sftp.json" || strings.HasSuffix(path, ".json") {
		targets, def, warns, err := ParseVSCode(data)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", rel, err)
		}
		p.Targets, p.Default, p.Warnings = targets, def, warns
		return p, nil
	}
	f, err := ParseTOML(data)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", rel, err)
	}
	p.Default = f.Default
	names := make([]string, 0, len(f.Targets))
	for n := range f.Targets {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		p.Targets = append(p.Targets, f.Targets[n])
	}
	return p, nil
}

// Target picks a target by name, the default, or the only one.
func (p *Project) Target(name string) (*Target, error) {
	if name == "" {
		name = p.Default
	}
	if name == "" {
		if len(p.Targets) == 1 {
			return p.Targets[0], nil
		}
		return nil, fmt.Errorf("%s defines several targets (%s); pick one with --target", p.Source, strings.Join(p.Names(), ", "))
	}
	for _, t := range p.Targets {
		if t.Name == name {
			return t, nil
		}
	}
	return nil, fmt.Errorf("target %q not found in %s (have: %s)", name, p.Source, strings.Join(p.Names(), ", "))
}

// Names lists target names in order.
func (p *Project) Names() []string {
	out := make([]string, len(p.Targets))
	for i, t := range p.Targets {
		out[i] = t.Name
	}
	return out
}

// DefaultKeychainRef is where hoist stores a password the user typed in.
func DefaultKeychainRef(t *Target) string {
	return "keychain:hoist/" + t.User + "@" + t.Host
}

// ToFile converts loaded targets for writing to hoist.toml. Plaintext secrets
// are dropped; a plaintext password becomes a Keychain reference.
func ToFile(p *Project) *File {
	f := &File{Default: p.Default, Targets: map[string]*Target{}}
	for _, t := range p.Targets {
		c := *t
		if c.PlainPassword != "" && c.Password == "" {
			c.Password = DefaultKeychainRef(t)
		}
		if c.PlainPassphrase != "" && c.Passphrase == "" {
			c.Passphrase = "keychain:hoist/" + t.User + "@" + t.Host + "#passphrase"
		}
		c.PlainPassword, c.PlainPassphrase = "", ""
		f.Targets[t.Name] = &c
	}
	return f
}
