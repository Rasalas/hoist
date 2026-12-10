package app

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/rasalas/hoist/internal/config"
	"github.com/rasalas/hoist/internal/remote"
)

// InitOptions are the flags of hoist init.
type InitOptions struct {
	FromVSCode bool
	Force      bool
	Name       string
	Env        string
	Protocol   string
	Host       string
	Port       int
	User       string
	RemoteRoot string
	Password   string
}

// Init creates .hoist/config.toml in the working directory (hoist init).
func (a *App) Init(ctx context.Context, o InitOptions) error {
	cwd := a.RT.Dir
	dest := filepath.Join(cwd, config.FileName)
	if _, err := os.Stat(dest); err == nil && !o.Force {
		return Usagef("%s already exists (use --force to overwrite)", config.FileName)
	}
	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		return err
	}
	if err := a.initConfig(ctx, cwd, dest, o); err != nil {
		return err
	}
	if err := a.ensureGitignore(cwd); err != nil {
		a.emit(Warn{Text: "could not update .gitignore: " + err.Error(), Now: true})
	}
	return nil
}

func (a *App) initConfig(ctx context.Context, cwd, dest string, o InitOptions) error {
	if o.FromVSCode {
		return a.initFromVSCode(ctx, cwd, dest)
	}
	if a.Interactive && (o.Host == "" || o.User == "" || o.RemoteRoot == "") {
		return a.initInteractive(ctx, cwd, dest, o)
	}
	if o.Host == "" || o.User == "" {
		if err := os.WriteFile(dest, []byte(initTemplate), 0o644); err != nil {
			return err
		}
		a.emit(Pass{Text: "Wrote " + config.FileName + " — fill in host, user and remote_root."})
		return nil
	}
	t := &config.Target{
		Name: o.Name, Env: o.Env, Protocol: strings.ToLower(o.Protocol),
		Host: o.Host, Port: o.Port, User: o.User,
		RemoteRoot: o.RemoteRoot, Password: o.Password,
	}
	if t.Password == "" {
		t.Password = config.DefaultKeychainRef(t)
	}
	if err := t.Validate(); err != nil {
		return Usage(err)
	}
	return a.writeConfig(dest, &config.File{Targets: map[string]*config.Target{t.Name: t}})
}

// ask asks one question with a default.
func (a *App) ask(ctx context.Context, q, def string) (string, error) {
	if def != "" {
		q += " [" + def + "]"
	}
	ans, err := a.Ask.Ask(ctx, "  "+q+": ")
	if err != nil {
		return "", err
	}
	if ans == "" {
		return def, nil
	}
	return ans, nil
}

// initInteractive asks for the connection, connects and picks remote_root.
func (a *App) initInteractive(ctx context.Context, cwd, dest string, o InitOptions) error {
	a.emit(Header{Command: "init", Context: []string{filepath.Base(cwd)}})
	t := &config.Target{Name: o.Name, Env: o.Env, Protocol: strings.ToLower(o.Protocol),
		Host: o.Host, Port: o.Port, User: o.User, Password: o.Password}
	var err error
	questions := []struct {
		label string
		v     *string
	}{{"Target name", &t.Name}, {"Environment: live, staging or dev", &t.Env}, {"Protocol: sftp, ftp, ftps or ftps-implicit", &t.Protocol}, {"Host", &t.Host}, {"User", &t.User}}
	if t.Host != "" && t.User != "" {
		questions = nil // given as flags: only the remote folder is missing
	}
	for _, q := range questions {
		def := *q.v
		if q.v == &t.Env && def == "" {
			def = config.EnvLive
		}
		for {
			if *q.v, err = a.ask(ctx, q.label, def); err != nil {
				return err
			}
			if *q.v != "" {
				break
			}
		}
	}
	if t.Env == config.EnvLive {
		t.Env = ""
	}
	if t.Password == "" {
		t.Password = config.DefaultKeychainRef(t)
	}
	if questions != nil {
		if t.Password, err = a.ask(ctx, "Password reference (keychain:..., pass://..., env:VAR)", t.Password); err != nil {
			return err
		}
	}
	t.RemoteRoot = "/"
	if err := t.Validate(); err != nil {
		return Usage(err)
	}
	a.emit(Line{})
	s := &Session{Project: &config.Project{Root: cwd, Source: config.FileName}, Target: t}
	defer a.emit(Idle{})
	c, err := a.connect(ctx, t, false)
	if err != nil {
		return Failure(err)
	}
	defer c.Close()
	a.emit(Idle{})
	a.targetCard(s, c.status())
	start := "/"
	if _, err := c.List(ctx, "/"); err != nil {
		start = remote.Home(c)
	}
	t.RemoteRoot = ""
	in := a.pickInput(ctx, s, c, PickDir, start)
	in.Title = "Choose the remote folder that matches this project"
	root, err := a.Ask.Pick(ctx, in)
	if err != nil {
		return err
	}
	t.RemoteRoot = root
	return a.writeConfig(dest, &config.File{Targets: map[string]*config.Target{t.Name: t}})
}

func (a *App) initFromVSCode(ctx context.Context, cwd, dest string) error {
	src := filepath.Join(cwd, config.VSCodeFile)
	if _, err := os.Stat(src); err != nil {
		return Usagef("%s not found in %s", config.VSCodeFile, cwd)
	}
	p, err := config.Load(cwd, src)
	if err != nil {
		return Usage(err)
	}
	f := config.ToFile(p)

	// Offer to move plaintext passwords into the Keychain. The value never
	// touches disk outside the Keychain.
	warn := func(m string) { a.emit(Warn{Text: m, Now: true}) }
	r := a.RT.newResolver(nil, warn)
	for _, t := range p.Targets {
		if t.PlainPassword == "" {
			continue
		}
		ref := f.Targets[t.Name].Password
		store := false
		if runtime.GOOS == "darwin" && a.RT.StdinTTY {
			if store, err = a.Ask.YesNo(fmt.Sprintf("Move the password for %s (%s@%s) from sftp.json into the macOS Keychain?", t.Name, t.User, t.Host), true); err != nil {
				return err
			}
		}
		if !store {
			warn(fmt.Sprintf("%s: password not stored; hoist will ask for it and offer to save it on first connect", t.Name))
			continue
		}
		if err := r.StoreKeychain(ctx, ref, t.PlainPassword); err != nil {
			warn(fmt.Sprintf("%s: %v", t.Name, err))
			continue
		}
		a.emit(Pass{Text: fmt.Sprintf("%s: password saved to the Keychain as %s", t.Name, ref)})
	}
	if err := a.writeConfig(dest, f); err != nil {
		return err
	}
	for _, t := range p.Targets {
		if t.PlainPassword != "" {
			a.emit(Info{Text: "Remove the plaintext \"password\" from " + config.VSCodeFile + " once hoist works for you.", Now: true})
			break
		}
	}
	return nil
}

func (a *App) writeConfig(dest string, f *config.File) error {
	data, err := config.Encode(f)
	if err != nil {
		return err
	}
	if _, err := config.ParseTOML(data); err != nil {
		return errors.New("generated config does not validate: " + err.Error())
	}
	if err := os.WriteFile(dest, data, 0o644); err != nil {
		return err
	}
	n := len(f.Targets)
	a.emit(Pass{Text: fmt.Sprintf("Wrote %s with %d %s", config.FileName, n, plural(n, "target"))})
	return nil
}

// gitignoreEntries keep personal overrides, backups, snapshots, plans and the hash cache out of the repository.
func gitignoreEntries() []string {
	return []string{"/.hoist/config.local.toml", "/.hoist/backups/", "/.hoist/snapshots/", "/.hoist/plans/", "/.hoist/cache/"}
}

// ensureGitignore appends the entries that .gitignore does not list yet.
func (a *App) ensureGitignore(dir string) error {
	p := filepath.Join(dir, ".gitignore")
	data, err := os.ReadFile(p)
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	have := map[string]bool{}
	for _, l := range strings.Split(string(data), "\n") {
		l = strings.TrimSpace(l)
		have[l], have["/"+l] = true, true
	}
	var add []string
	for _, e := range gitignoreEntries() {
		if !have[e] {
			add = append(add, e)
		}
	}
	if len(add) == 0 {
		return nil
	}
	var b strings.Builder
	b.Write(data)
	if len(data) > 0 && !strings.HasSuffix(string(data), "\n") {
		b.WriteString("\n")
	}
	if len(data) > 0 {
		b.WriteString("\n")
	}
	b.WriteString("# hoist: personal overrides, deploy backups, snapshots and saved plans\n")
	for _, e := range add {
		b.WriteString(e + "\n")
	}
	if err := os.WriteFile(p, []byte(b.String()), 0o644); err != nil {
		return err
	}
	a.emit(Info{Text: "Added " + strings.Join(add, ", ") + " to .gitignore", Now: true})
	return nil
}

const initTemplate = `# hoist deploy targets. See https://github.com/rasalas/hoist#configuration
# Passwords are references only: keychain:<service>/<account>, pass://<vault>/<item>/<field> or env:VAR.
# Personal overrides go in .hoist/config.local.toml (gitignored).

# default = "production"

[targets.production]
# env = "live"                # live (default), staging or dev; LIVE needs --plan/--apply without a terminal
protocol = "sftp"             # ftp (tries TLS first), ftps, ftps-implicit or sftp
host = ""
# port = 22
user = ""
remote_root = ""              # e.g. "/var/www/html" or "httpdocs" (relative to the login directory)
# local_root = "public"       # local folder that maps to remote_root (default: project root)
# password = "keychain:hoist/user@example.com"
# private_key = "~/.ssh/id_ed25519"   # sftp only
# passphrase = "env:KEY_PASSPHRASE"
# ignore = ["/tests", "*.md"]
# include = ["vendor/**", "dist/**"]   # deploy these even though .gitignore excludes them
# ignore_file = ".gitignore"  # default
# use_temp_file = true        # upload to a temp name, then rename
# tls_verify = true           # ftp/ftps certificate verification
`
