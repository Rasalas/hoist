// Package config loads hoist targets from .hoist/config.toml or .vscode/sftp.json.
package config

import (
	"bytes"
	"errors"
	"fmt"
	"github.com/rasalas/hoist/internal/realpath"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/BurntSushi/toml"

	"github.com/rasalas/hoist/internal/remote"
)

// Dir holds hoist's project files. It is never uploaded.
const Dir = ".hoist"

// Project-relative paths inside Dir, slash-separated as hoist shows them on
// every OS; filepath.Join turns them into native paths.
const (
	FileName      = Dir + "/config.toml"       // committed, references only
	LocalFileName = Dir + "/config.local.toml" // gitignored personal overrides
	BackupsDir    = Dir + "/backups"           // gitignored deploy backups
	SnapshotsDir  = Dir + "/snapshots"         // gitignored copies of the server (hoist backup)
	PlansDir      = Dir + "/plans"             // gitignored plans saved by --plan
	CacheDir      = Dir + "/cache"             // gitignored local hash cache
	LogsDir       = Dir + "/logs"              // gitignored logs of hoist task run
	PullsDir      = Dir + "/pulls"             // gitignored pulled record and local backups of hoist pull
)

// VSCodeFile is the VS Code SFTP extension config, relative to the project root.
const VSCodeFile = ".vscode/sftp.json"

// Protocols hoist understands.
const (
	FTP          = "ftp"           // explicit TLS attempted first, plaintext fallback
	FTPS         = "ftps"          // explicit TLS required
	FTPSImplicit = "ftps-implicit" // implicit TLS, usually port 990
	SFTP         = "sftp"
	SSH          = "ssh" // SFTP plus a shell: releases and tasks
)

// Environments. Anything not marked staging or dev is treated as live.
const (
	EnvLive    = "live"
	EnvStaging = "staging"
	EnvDev     = "dev"
)

// ErrNotFound means neither .hoist/config.toml nor .vscode/sftp.json was found.
var ErrNotFound = errors.New("no .hoist/config.toml or .vscode/sftp.json found")

// Target is one deploy destination.
type Target struct {
	Name       string   `toml:"-"`
	Env        string   `toml:"env,omitempty"`
	Protocol   string   `toml:"protocol"`
	Host       string   `toml:"host"`
	Port       int      `toml:"port,omitempty"`
	User       string   `toml:"user"`
	Password   string   `toml:"password,omitempty"` // secret reference, never plaintext
	PrivateKey string   `toml:"private_key,omitempty"`
	Passphrase string   `toml:"passphrase,omitempty"` // secret reference
	RemoteRoot string   `toml:"remote_root"`
	LocalRoot  string   `toml:"local_root,omitempty"`
	Ignore     []string `toml:"ignore,omitempty"`
	Include    []string `toml:"include,omitempty"` // deployed even when the ignore file excludes them
	// IncludeWithRanges is accepted for old configs; range pushes check include files by default (ADR 029).
	IncludeWithRanges bool   `toml:"include_with_ranges,omitempty"`
	IgnoreFile        string `toml:"ignore_file,omitempty"`
	UseTempFile       *bool  `toml:"use_temp_file,omitempty"`
	TLSVerify         *bool  `toml:"tls_verify,omitempty"`
	// TLSServerName is the name the FTPS certificate is checked against when
	// it differs from Host, e.g. connecting by IP to a shared host.
	TLSServerName string `toml:"tls_server_name,omitempty"`
	// Strategy overrides the deploy strategy inferred from the protocol (ADR 027).
	Strategy string `toml:"strategy,omitempty"`
	// Risky adds gitignore-style patterns to hoist's list of risky files;
	// AllowRisky takes files off it (ADR 033).
	Risky      []string `toml:"risky,omitempty"`
	AllowRisky []string `toml:"allow_risky,omitempty"`
	// AllowConflictMarkers are gitignore-style patterns for files that contain
	// conflict markers on purpose, such as a page about git (ADR 058).
	AllowConflictMarkers []string `toml:"allow_conflict_markers,omitempty"`
	// SiteURL is the public address of the web root, for hoist doctor.
	SiteURL string `toml:"url,omitempty"`
	// MaxDeletes and MaxDeletesPercent bound the deletes of a push before it
	// needs an extra confirmation (ADR 047); 0 turns a check off.
	MaxDeletes        *int `toml:"max_deletes,omitempty"`
	MaxDeletesPercent *int `toml:"max_deletes_percent,omitempty"`
	// PublicDir is the web folder inside the deployed tree, e.g. "public" for Laravel.
	PublicDir string `toml:"public_dir,omitempty"`

	// Release targets (strategy releases, ADR 035).
	// Shared paths live in shared/ and are linked into every release; a trailing / marks a folder.
	Shared       []string `toml:"shared,omitempty"`
	KeepReleases *int     `toml:"keep_releases,omitempty"`
	// Docroot is a fixed web folder hoist turns into a link to WebRoot once.
	Docroot  string `toml:"docroot,omitempty"`
	Transfer string `toml:"transfer,omitempty"`
	Build    *Build `toml:"build,omitempty"`

	// SSH targets: the server's php and composer, the command that resets
	// PHP-FPM's OPcache, and the tasks each hook runs.
	PHP          string `toml:"php,omitempty"`
	Composer     string `toml:"composer,omitempty"`
	OpcacheReset string `toml:"opcache_reset,omitempty"`
	Tasks        *Hooks `toml:"tasks,omitempty"`

	// ConnectTimeout limits connecting (Go duration, default 20s).
	ConnectTimeout string `toml:"connect_timeout,omitempty"`
	// SSH logins (sftp and ssh): the ssh config file instead of
	// ~/.ssh/config, the agent socket instead of SSH_AUTH_SOCK, prompts
	// for keyboard-interactive questions, and jump hosts with their own logins.
	SSHConfig       string  `toml:"ssh_config,omitempty"`
	Agent           string  `toml:"agent,omitempty"`
	InteractiveAuth bool    `toml:"interactive_auth,omitempty"`
	Jumps           []*Jump `toml:"jump,omitempty"`

	// Only set when read from sftp.json; never written back.
	PlainPassword   string   `toml:"-"`
	PlainPassphrase string   `toml:"-"`
	AskPassphrase   bool     `toml:"-"`
	DisplayName     string   `toml:"-"`
	PlainAnswers    []string `toml:"-"` // interactiveAuth answers
	// VSCodeIgnored are the sftp.json fields of workflows hoist replaces.
	VSCodeIgnored []string `toml:"-"`
}

// Jump is a host logged in to before the target, with its own login.
type Jump struct {
	Host            string `toml:"host"`
	Port            int    `toml:"port,omitempty"`
	User            string `toml:"user,omitempty"`
	Password        string `toml:"password,omitempty"` // secret reference
	PrivateKey      string `toml:"private_key,omitempty"`
	Passphrase      string `toml:"passphrase,omitempty"` // secret reference
	Agent           string `toml:"agent,omitempty"`
	InteractiveAuth bool   `toml:"interactive_auth,omitempty"`

	PlainPassword   string   `toml:"-"`
	PlainPassphrase string   `toml:"-"`
	AskPassphrase   bool     `toml:"-"`
	PlainAnswers    []string `toml:"-"`
}

// Login renders user@host:port of a jump host for display.
func (j *Jump) Login() string {
	s := j.Host
	if j.User != "" {
		s = url.User(j.User).String() + "@" + s
	}
	if j.Port != 0 {
		s += ":" + strconv.Itoa(j.Port)
	}
	return s
}

// DefaultConnectTimeout is the connect timeout without connect_timeout.
const DefaultConnectTimeout = 20 * time.Second

// Timeout is connect_timeout, or the default.
func (t *Target) Timeout() time.Duration {
	if d, err := time.ParseDuration(t.ConnectTimeout); err == nil && d > 0 {
		return d
	}
	return DefaultConnectTimeout
}

// Build runs tasks in a clean local checkout before a release is uploaded.
type Build struct {
	Tasks   []string          `toml:"tasks,omitempty"`
	Cache   []string          `toml:"cache,omitempty"`   // folders kept between builds
	Include []string          `toml:"include,omitempty"` // gitignored build output to deploy
	Env     map[string]string `toml:"env,omitempty"`     // literals or secret references
}

// Hooks name the tasks a release target runs around the switch.
type Hooks struct {
	BeforeSwitch  []string `toml:"before_switch,omitempty"`
	AfterSwitch   []string `toml:"after_switch,omitempty"`
	AfterRollback []string `toml:"after_rollback,omitempty"`
}

// Task is a command defined under [tasks.<name>]: a shell command (run),
// or a PHP file or an artisan command, which also run through the PHP agent
// on targets without a shell (ADR 052).
type Task struct {
	Run         string `toml:"run,omitempty"`
	PHP         string `toml:"php,omitempty"`        // a project file returning callable(array $ctx): int
	Artisan     string `toml:"artisan,omitempty"`    // an artisan command line, split like a shell without expansions
	Where       string `toml:"where,omitempty"`      // remote (default) or local
	Timeout     string `toml:"timeout,omitempty"`    // Go duration, default 10m
	OnFailure   string `toml:"on_failure,omitempty"` // fail (default) or warn
	Destructive bool   `toml:"destructive,omitempty"`
}

// File is the on-disk shape of .hoist/config.toml.
type File struct {
	Default string             `toml:"default,omitempty"`
	Targets map[string]*Target `toml:"targets"`
	Tasks   map[string]*Task   `toml:"tasks,omitempty"`
}

// Project is a loaded configuration.
type Project struct {
	Root     string // absolute project directory (parent of .hoist)
	Source   string // config path relative to Root
	Local    string // merged override file relative to Root, if any
	Default  string
	Targets  []*Target
	Tasks    map[string]*Task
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
	case SFTP, SSH:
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

// Endpoint is what the transport needs to log in. SSH logins get the port
// only when it is set, so ~/.ssh/config can supply it.
func (t *Target) Endpoint() remote.Endpoint {
	port := t.EffectivePort()
	if t.Protocol == SFTP || t.Protocol == SSH {
		port = t.Port
	}
	return remote.Endpoint{Protocol: t.Protocol, Host: t.Host, Port: port, User: t.User,
		PrivateKey: t.PrivateKey, TLSServerName: t.TLSServerName, VerifyTLS: t.VerifyTLS()}
}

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
	return fmt.Sprintf("%s://%s:%d%s", scheme, t.Login(), t.EffectivePort(), root)
}

// Login renders user@host for display. An @ inside the user name (common on
// shared hosting) is percent-encoded so the host stays unambiguous.
func (t *Target) Login() string {
	if t.User == "" {
		return t.Host
	}
	return url.User(t.User).String() + "@" + t.Host
}

// Release-folder names; meta owns them (meta.CurrentLink, meta.SharedDir),
// but config cannot import meta: meta's integration tests import config.
const (
	currentLink = "current"
	sharedDir   = "shared"
)

// AgentTasks reports whether the target's tasks run through the temporary
// PHP agent (ADR 052): every protocol without a shell.
func (t *Target) AgentTasks() bool { return t.Protocol != SSH }

// IsReleases reports whether runs deploy into release folders behind a
// current symlink: strategy releases, or auto on protocol ssh.
func (t *Target) IsReleases() bool {
	switch t.Strategy {
	case StrategyReleases:
		return true
	case "", StrategyAuto:
		return t.Protocol == SSH
	}
	return false
}

// DefaultKeepReleases is how many releases stay on the server without keep_releases.
const DefaultKeepReleases = 5

// Keep is how many releases stay on the server, the live one included.
func (t *Target) Keep() int {
	if t.KeepReleases == nil {
		return DefaultKeepReleases
	}
	return *t.KeepReleases
}

// Defaults of max_deletes and max_deletes_percent.
const (
	DefaultMaxDeletes        = 50
	DefaultMaxDeletesPercent = 20
)

// DeleteLimits are max_deletes and max_deletes_percent with their defaults.
func (t *Target) DeleteLimits() (files, percent int) {
	files, percent = DefaultMaxDeletes, DefaultMaxDeletesPercent
	if t.MaxDeletes != nil {
		files = *t.MaxDeletes
	}
	if t.MaxDeletesPercent != nil {
		percent = *t.MaxDeletesPercent
	}
	return files, percent
}

// DocrootPath is docroot relative to the login folder ("~/" dropped) or absolute.
func (t *Target) DocrootPath() string {
	return path.Clean(strings.TrimPrefix(t.Docroot, "~/"))
}

// MetaRoot is where the server's .hoist/ folder lives: always the remote root.
func (t *Target) MetaRoot() string { return t.RemoteRoot }

// LiveRoot is the folder holding the deployed files: the remote root, or
// its current symlink for a releases target.
func (t *Target) LiveRoot() string {
	if t.IsReleases() {
		return remote.Join(t.RemoteRoot, currentLink)
	}
	return t.RemoteRoot
}

// SharedRoot holds files that outlive releases; empty for other targets.
func (t *Target) SharedRoot() string {
	if t.IsReleases() {
		return remote.Join(t.RemoteRoot, sharedDir)
	}
	return ""
}

// WebRoot is the folder the web server serves: LiveRoot plus public_dir.
func (t *Target) WebRoot() string {
	if t.PublicDir == "" {
		return t.LiveRoot()
	}
	return remote.Join(t.LiveRoot(), t.PublicDir)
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
// Deploy strategies a target can name (ADR 027). auto infers one from the protocol.
const (
	StrategyAuto      = "auto"
	StrategyFilePhase = "filephase"
	StrategyReleases  = "releases"
)

func (t *Target) Validate() error {
	switch t.Protocol {
	case FTP, FTPS, FTPSImplicit, SFTP, SSH:
	case "":
		return fmt.Errorf("target %q: protocol is required (ftp, ftps, ftps-implicit, sftp or ssh)", t.Name)
	default:
		return fmt.Errorf("target %q: unknown protocol %q (want ftp, ftps, ftps-implicit, sftp or ssh)", t.Name, t.Protocol)
	}
	switch t.Env {
	case "", EnvLive, EnvStaging, EnvDev:
	default:
		return fmt.Errorf("target %q: unknown env %q (want live, staging or dev)", t.Name, t.Env)
	}
	if t.Host == "" {
		return fmt.Errorf("target %q: host is required", t.Name)
	}
	if t.User == "" && t.Protocol != SSH {
		return fmt.Errorf("target %q: user is required", t.Name)
	}
	if t.Password != "" && !IsSecretRef(t.Password) {
		return fmt.Errorf("target %q: password must be a reference (keychain:, pass:// or env:), not a plaintext password", t.Name)
	}
	if t.Passphrase != "" && !IsSecretRef(t.Passphrase) {
		return fmt.Errorf("target %q: passphrase must be a reference (keychain:, pass:// or env:)", t.Name)
	}
	isSSH := t.Protocol == SFTP || t.Protocol == SSH
	if t.TLSServerName != "" && isSSH {
		return fmt.Errorf("target %q: tls_server_name only applies to ftp, ftps and ftps-implicit", t.Name)
	}
	if t.PrivateKey != "" && !isSSH {
		return fmt.Errorf("target %q: private_key only applies to sftp and ssh", t.Name)
	}
	if !isSSH {
		for key, set := range map[string]bool{"ssh_config": t.SSHConfig != "", "agent": t.Agent != "", "interactive_auth": t.InteractiveAuth, "jump": len(t.Jumps) > 0} {
			if set {
				return fmt.Errorf("target %q: %s only applies to sftp and ssh", t.Name, key)
			}
		}
	}
	if t.SSHConfig != "" && !filepath.IsAbs(t.SSHConfig) && !strings.HasPrefix(t.SSHConfig, "~/") {
		return fmt.Errorf("target %q: ssh_config must be an absolute path or start with ~/, got %q", t.Name, t.SSHConfig)
	}
	if strings.EqualFold(t.Agent, "pageant") {
		return fmt.Errorf("target %q: hoist does not talk to Pageant; use the OpenSSH agent or IdentityAgent in ~/.ssh/config", t.Name)
	}
	if t.ConnectTimeout != "" {
		if d, err := time.ParseDuration(t.ConnectTimeout); err != nil || d <= 0 {
			return fmt.Errorf("target %q: connect_timeout must be a duration like \"15s\", got %q", t.Name, t.ConnectTimeout)
		}
	}
	for i, j := range t.Jumps {
		switch {
		case j == nil || j.Host == "":
			return fmt.Errorf("target %q: jump %d needs a host", t.Name, i+1)
		case j.Password != "" && !IsSecretRef(j.Password):
			return fmt.Errorf("target %q: jump %s: password must be a reference (keychain:, pass:// or env:)", t.Name, j.Host)
		case j.Passphrase != "" && !IsSecretRef(j.Passphrase):
			return fmt.Errorf("target %q: jump %s: passphrase must be a reference (keychain:, pass:// or env:)", t.Name, j.Host)
		case strings.EqualFold(j.Agent, "pageant"):
			return fmt.Errorf("target %q: jump %s: hoist does not talk to Pageant; use the OpenSSH agent", t.Name, j.Host)
		case j.Port < 0 || j.Port > 65535:
			return fmt.Errorf("target %q: jump %s: bad port %d", t.Name, j.Host, j.Port)
		}
	}
	switch t.Strategy {
	case "", StrategyAuto, StrategyFilePhase:
	case StrategyReleases:
		if t.Protocol != SSH {
			return fmt.Errorf("target %q: strategy releases needs protocol = \"ssh\" (commands on the server)", t.Name)
		}
	default:
		return fmt.Errorf("target %q: unknown strategy %q (want auto, filephase or releases)", t.Name, t.Strategy)
	}
	if t.PublicDir != "" {
		if err := checkRelDir(t.PublicDir); err != nil {
			return fmt.Errorf("target %q: public_dir %w", t.Name, err)
		}
	}
	if t.SiteURL != "" {
		u, err := url.Parse(t.SiteURL)
		if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
			return fmt.Errorf("target %q: url must be the site's address, like https://example.com/shop", t.Name)
		}
	}
	if t.MaxDeletes != nil && *t.MaxDeletes < 0 {
		return fmt.Errorf("target %q: max_deletes must be 0 (off) or more, got %d", t.Name, *t.MaxDeletes)
	}
	if t.MaxDeletesPercent != nil && (*t.MaxDeletesPercent < 0 || *t.MaxDeletesPercent > 100) {
		return fmt.Errorf("target %q: max_deletes_percent must be between 0 (off) and 100, got %d", t.Name, *t.MaxDeletesPercent)
	}
	if err := t.validateReleases(); err != nil {
		return fmt.Errorf("target %q: %w", t.Name, err)
	}
	if t.Protocol != SSH {
		for key, set := range map[string]bool{"php": t.PHP != "", "composer": t.Composer != "", "opcache_reset": t.OpcacheReset != ""} {
			if set {
				return fmt.Errorf("target %q: %s needs protocol = \"ssh\" (commands on the server)", t.Name, key)
			}
		}
	}
	return nil
}

// Transfer modes for uploading a release.
const (
	TransferAuto  = "auto"
	TransferTar   = "tar"
	TransferRsync = "rsync"
)

// validateReleases checks the keys that only release targets use.
func (t *Target) validateReleases() error {
	if !t.IsReleases() {
		for key, set := range map[string]bool{"shared": len(t.Shared) > 0, "keep_releases": t.KeepReleases != nil,
			"docroot": t.Docroot != "", "transfer": t.Transfer != "", "build": t.Build != nil} {
			if set {
				return fmt.Errorf("%s only applies to release targets (protocol = \"ssh\" with strategy auto or releases)", key)
			}
		}
		return nil
	}
	if t.KeepReleases != nil && *t.KeepReleases < 1 {
		return fmt.Errorf("keep_releases must be at least 1, got %d", *t.KeepReleases)
	}
	seen := map[string]string{}
	for _, sp := range t.Shared {
		p := strings.TrimSuffix(sp, "/")
		if err := checkRelDir(sp); err != nil || p == Dir || strings.HasPrefix(p, Dir+"/") {
			return fmt.Errorf("shared path %q must be a plain path inside the project, outside .hoist/", sp)
		}
		for q, orig := range seen {
			if p == q || strings.HasPrefix(p, q+"/") || strings.HasPrefix(q, p+"/") {
				return fmt.Errorf("shared paths %q and %q overlap", orig, sp)
			}
		}
		seen[p] = sp
	}
	if t.Docroot != "" {
		d := t.DocrootPath()
		if t.Docroot == "~" || d == "." || d == "/" || strings.HasPrefix(d, "../") || d == ".." || strings.Contains(t.Docroot, `\`) {
			return fmt.Errorf("docroot %q must name the web folder, like ~/public_html or /var/www/html", t.Docroot)
		}
		root := path.Clean(t.RemoteRoot)
		if d == root || root == "." || root == "/" || strings.HasPrefix(d, root+"/") || strings.HasPrefix(root, d+"/") {
			return fmt.Errorf("docroot %q must lie outside remote_root %q, which holds the releases", t.Docroot, t.RemoteRoot)
		}
	}
	switch t.Transfer {
	case "", TransferAuto, TransferTar:
	case TransferRsync:
		if t.Password != "" {
			return errors.New("transfer = \"rsync\" runs your ssh and needs key or agent logins; remove password or use transfer = \"tar\"")
		}
	default:
		return fmt.Errorf("unknown transfer %q (want auto, tar or rsync)", t.Transfer)
	}
	if b := t.Build; b != nil {
		for _, p := range b.Cache {
			if err := checkRelDir(p); err != nil {
				return fmt.Errorf("build.cache %w", err)
			}
		}
		for _, p := range b.Include {
			if strings.TrimSpace(p) == "" {
				return errors.New("build.include has an empty pattern")
			}
		}
		for k := range b.Env {
			if !envNameRE.MatchString(k) {
				return fmt.Errorf("build.env: %q is not a variable name", k)
			}
		}
	}
	return nil
}

var envNameRE = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// checkRelDir accepts a clean, relative, slash-separated folder inside the deployed tree.
func checkRelDir(d string) error {
	switch {
	case strings.HasPrefix(d, "/") || strings.Contains(d, `\`):
		return fmt.Errorf("%q must be relative to the project, with / separators", d)
	case path.Clean(d) != strings.TrimSuffix(d, "/") || d == "." || d == ".." || strings.HasPrefix(d, "../"):
		return fmt.Errorf("%q must be a plain folder inside the project", d)
	}
	return nil
}

// ParseTOML decodes and validates config.toml content.
func ParseTOML(data []byte) (*File, error) {
	f, err := decodeStrict(data)
	if err != nil {
		return nil, err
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
	if err := validateTasks(f); err != nil {
		return nil, err
	}
	if f.Default != "" && f.Targets[f.Default] == nil {
		return nil, fmt.Errorf("default target %q is not defined", f.Default)
	}
	return f, nil
}

// decodeStrict decodes without validating targets but rejects unknown keys.
func decodeStrict(data []byte) (*File, error) {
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
	return &f, nil
}

// MergeTOML overlays local onto base: tables merge key by key, any other value
// (including arrays) from local replaces the one in base.
func MergeTOML(base, local []byte) ([]byte, error) {
	var b, l map[string]any
	if _, err := toml.Decode(string(base), &b); err != nil {
		return nil, err
	}
	if _, err := toml.Decode(string(local), &l); err != nil {
		return nil, err
	}
	mergeMaps(b, l)
	var buf bytes.Buffer
	if err := toml.NewEncoder(&buf).Encode(b); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func mergeMaps(dst, src map[string]any) {
	for k, v := range src {
		sm, sok := v.(map[string]any)
		dm, dok := dst[k].(map[string]any)
		if sok && dok {
			mergeMaps(dm, sm)
			continue
		}
		dst[k] = v
	}
}

// Encode renders a File as TOML with a short header.
func Encode(f *File) ([]byte, error) {
	var buf bytes.Buffer
	buf.WriteString("# hoist deploy targets. See https://github.com/rasalas/hoist#configuration\n")
	buf.WriteString("# Passwords are references only: keychain:<service>/<account>, pass://<vault>/<item>/<field> or env:VAR.\n")
	buf.WriteString("# Personal overrides go in .hoist/config.local.toml (gitignored).\n\n")
	enc := toml.NewEncoder(&buf)
	enc.Indent = ""
	if err := enc.Encode(f); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// Load finds and parses the config. With explicit set, only that file is read
// (plus config.local.toml next to it when it is a .hoist/config.toml).
// Otherwise it searches dir and its parents for .hoist/config.toml, then
// .vscode/sftp.json, stopping at the first directory that contains a .git entry.
func Load(dir, explicit string) (*Project, error) {
	if explicit != "" {
		abs, err := filepath.Abs(explicit)
		if err != nil {
			return nil, err
		}
		abs = realpath.Path(abs)
		root := filepath.Dir(abs)
		if b := filepath.Base(root); b == ".vscode" || b == Dir {
			root = filepath.Dir(root)
		}
		return loadFile(root, abs)
	}
	dir, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	dir = realpath.Dir(dir)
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
	} else {
		rel = filepath.ToSlash(rel)
	}
	p := &Project{Root: root, Source: rel}
	localPath := filepath.Join(root, LocalFileName)
	_, localErr := os.Stat(localPath)
	hasLocal := localErr == nil
	if filepath.Base(path) == "sftp.json" || strings.HasSuffix(path, ".json") {
		targets, def, warns, err := ParseVSCode(data)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", rel, err)
		}
		p.Targets, p.Default, p.Warnings = targets, def, warns
		if hasLocal {
			p.Warnings = append(p.Warnings, LocalFileName+" is ignored without "+FileName)
		}
		return p, nil
	}
	if _, err := decodeStrict(data); err != nil {
		return nil, fmt.Errorf("%s: %w", rel, err)
	}
	src := rel
	if hasLocal && path == filepath.Join(root, FileName) {
		local, err := os.ReadFile(localPath)
		if err != nil {
			return nil, err
		}
		if _, err := decodeStrict(local); err != nil {
			return nil, fmt.Errorf("%s: %w", LocalFileName, err)
		}
		if data, err = MergeTOML(data, local); err != nil {
			return nil, fmt.Errorf("%s: %w", LocalFileName, err)
		}
		p.Local = LocalFileName
		src = rel + " + " + LocalFileName
	}
	f, err := ParseTOML(data)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", src, err)
	}
	p.Default, p.Tasks = f.Default, f.Tasks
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

// ToFile converts loaded targets for writing to config.toml. Plaintext secrets
// are dropped; a plaintext password becomes a Keychain reference.
func ToFile(p *Project) *File {
	f := &File{Default: p.Default, Targets: map[string]*Target{}, Tasks: p.Tasks}
	for _, t := range p.Targets {
		c := *t
		if c.PlainPassword != "" && c.Password == "" {
			c.Password = DefaultKeychainRef(t)
		}
		if c.PlainPassphrase != "" && c.Passphrase == "" {
			c.Passphrase = "keychain:hoist/" + t.User + "@" + t.Host + "#passphrase"
		}
		c.PlainPassword, c.PlainPassphrase, c.PlainAnswers = "", "", nil
		c.Jumps = nil
		for _, j := range t.Jumps {
			jc := *j
			if jc.PlainPassword != "" && jc.Password == "" {
				jc.Password = JumpKeychainRef(j)
			}
			if jc.PlainPassphrase != "" && jc.Passphrase == "" {
				jc.Passphrase = JumpKeychainRef(j) + "#passphrase"
			}
			jc.PlainPassword, jc.PlainPassphrase, jc.PlainAnswers = "", "", nil
			c.Jumps = append(c.Jumps, &jc)
		}
		f.Targets[t.Name] = &c
	}
	return f
}

// JumpKeychainRef is where hoist stores the password of a jump host.
func JumpKeychainRef(j *Jump) string {
	return "keychain:hoist/" + j.User + "@" + j.Host
}
