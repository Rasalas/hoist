package app

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/rasalas/hoist/internal/config"
	"github.com/rasalas/hoist/internal/remote"
	"github.com/rasalas/hoist/internal/secret"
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
	cwd := a.dir()
	dest := filepath.Join(cwd, config.FileName)
	if _, err := os.Stat(dest); err == nil && !o.Force {
		return Usagef("%s already exists (use --force to overwrite)", config.FileName)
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
	ssh := strings.EqualFold(o.Protocol, config.SSH)
	if o.Host == "" || (o.User == "" && !ssh) {
		if err := writeConfigFile(dest, []byte(initTemplate)); err != nil {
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
	if t.Password == "" && !ssh {
		t.Password = config.DefaultKeychainRef(t)
	}
	if ssh {
		t.Shared, t.PublicDir = suggestLayout(cwd)
	}
	if err := t.Validate(); err != nil {
		return Usage(err)
	}
	return a.writeConfig(dest, &config.File{Targets: map[string]*config.Target{t.Name: t}})
}

// suggestLayout proposes shared paths and public_dir for a release target
// from the project's framework: Laravel, WordPress, or nothing.
func suggestLayout(dir string) (shared []string, public string) {
	has := func(p string) bool { _, err := os.Stat(filepath.Join(dir, p)); return err == nil }
	switch {
	case has("artisan"):
		return []string{".env", "storage/"}, "public"
	case has("wp-config.php") || has("wp-content"):
		return []string{"wp-config.php", "wp-content/uploads/"}, ""
	}
	return nil, ""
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
	}{{"Target name", &t.Name}, {"Environment: live, staging or dev", &t.Env}, {"Protocol: ssh, sftp, ftp, ftps or ftps-implicit", &t.Protocol},
		{"Host (or a Host alias from ~/.ssh/config)", &t.Host}, {"User", &t.User}}
	if t.Host != "" && (t.User != "" || t.Protocol == config.SSH) {
		questions = nil // given as flags: only the remote folder is missing
	}
	for _, q := range questions {
		def := *q.v
		if q.v == &t.Env && def == "" {
			def = config.EnvLive
		}
		label := q.label
		optional := q.v == &t.User && strings.EqualFold(t.Protocol, config.SSH)
		if optional {
			label = "User (empty: from ~/.ssh/config, else your login name)"
		}
		for {
			if *q.v, err = a.ask(ctx, label, def); err != nil {
				return err
			}
			if *q.v != "" || optional {
				break
			}
		}
		if q.v == &t.Protocol {
			t.Protocol = strings.ToLower(t.Protocol)
		}
	}
	if t.Env == config.EnvLive {
		t.Env = ""
	}
	// Key and agent logins over SSH need no password; hoist asks only when the server wants one.
	keyLogin := t.Protocol == config.SSH || t.Protocol == config.SFTP
	if t.Password == "" && !keyLogin {
		t.Password = config.DefaultKeychainRef(t)
	}
	if questions != nil && !keyLogin {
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
	if keyLogin && t.Password == "" && len(c.dialer.sources) > 0 {
		// The server asked for a password: record where hoist finds it next time.
		if t.Password, err = a.ask(ctx, "Password reference (keychain:..., pass://..., env:VAR)", config.DefaultKeychainRef(t)); err != nil {
			return err
		}
	}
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
	if t.IsReleases() {
		if err := a.askLayout(ctx, cwd, t); err != nil {
			return err
		}
	}
	return a.writeConfig(dest, &config.File{Targets: map[string]*config.Target{t.Name: t}})
}

// askLayout asks for the shared paths and the web folder of a release target.
func (a *App) askLayout(ctx context.Context, cwd string, t *config.Target) error {
	shared, public := suggestLayout(cwd)
	a.emit(Info{Text: "Each push builds a release in " + t.RemoteRoot + "/releases and points " + t.RemoteRoot + "/current at it. " +
		"Shared paths live in " + t.RemoteRoot + "/shared and are linked into every release; end folders with /.", Now: true})
	ans, err := a.ask(ctx, "Shared paths, comma-separated (empty: none)", strings.Join(shared, ", "))
	if err != nil {
		return err
	}
	t.Shared = nil
	for _, p := range strings.Split(ans, ",") {
		if p = strings.TrimSpace(p); p != "" {
			t.Shared = append(t.Shared, p)
		}
	}
	if t.PublicDir, err = a.ask(ctx, "Web folder inside the project, served by the web server (public_dir; empty: the project root)", public); err != nil {
		return err
	}
	if err := t.Validate(); err != nil {
		return Usage(err)
	}
	return nil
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
	a.warnings(p)
	f := config.ToFile(p)

	// Offer to move plaintext passwords into the credential store. The value
	// never touches disk outside it.
	warn := func(m string) { a.emit(Warn{Text: m, Now: true}) }
	r := a.RT.newResolver(nil, warn)
	type plain struct{ name, login, ref, value string }
	var plains []plain
	for _, t := range p.Targets {
		for i, j := range t.Jumps {
			if j.PlainPassword != "" {
				plains = append(plains, plain{t.Name + " (jump host " + j.Host + ")", j.User + "@" + j.Host, f.Targets[t.Name].Jumps[i].Password, j.PlainPassword})
			}
		}
		if t.PlainPassword != "" {
			plains = append(plains, plain{t.Name, t.User + "@" + t.Host, f.Targets[t.Name].Password, t.PlainPassword})
		}
	}
	for _, pw := range plains {
		store := false
		if a.RT.SecretStore != nil && a.RT.StdinTTY {
			if store, err = a.Ask.YesNo(fmt.Sprintf("Move the password for %s (%s) from sftp.json into the %s?", pw.name, pw.login, secret.StoreName()), true); err != nil {
				return err
			}
		}
		if !store {
			warn(fmt.Sprintf("%s: password not stored; hoist will ask for it and offer to save it on first connect", pw.name))
			continue
		}
		if err := r.Save(ctx, pw.ref, pw.value); err != nil {
			warn(fmt.Sprintf("%s: %v", pw.name, err))
			continue
		}
		a.emit(Pass{Text: fmt.Sprintf("%s: password saved to the %s as %s", pw.name, secret.StoreName(), pw.ref)})
	}
	if err := a.writeConfig(dest, f); err != nil {
		return err
	}
	for _, t := range p.Targets {
		if note := vscodeIgnored(t); note != "" {
			a.emit(Info{Text: note, Now: true})
		}
		if len(t.PlainAnswers) > 0 || hopAnswers(t) {
			a.emit(Info{Text: t.Name + ": the interactiveAuth answers stay in " + config.VSCodeFile + "; interactive_auth = true makes hoist ask for them", Now: true})
		}
	}
	if len(plains) > 0 {
		a.emit(Info{Text: "Remove the plaintext \"password\" from " + config.VSCodeFile + " once hoist works for you.", Now: true})
	}
	return nil
}

func hopAnswers(t *config.Target) bool {
	for _, j := range t.Jumps {
		if len(j.PlainAnswers) > 0 {
			return true
		}
	}
	return false
}

func (a *App) writeConfig(dest string, f *config.File) error {
	data, err := config.Encode(f)
	if err != nil {
		return err
	}
	if _, err := config.ParseTOML(data); err != nil {
		return errors.New("generated config does not validate: " + err.Error())
	}
	if err := writeConfigFile(dest, data); err != nil {
		return err
	}
	n := len(f.Targets)
	a.emit(Pass{Text: fmt.Sprintf("Wrote %s with %d %s", config.FileName, n, plural(n, "target"))})
	return nil
}

// writeConfigFile creates .hoist only now, so a cancelled init leaves nothing behind.
func writeConfigFile(dest string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		return err
	}
	return os.WriteFile(dest, data, 0o644)
}

// gitignoreEntries keep personal overrides, backups, snapshots, plans and the hash cache out of the repository.
func gitignoreEntries() []string {
	return []string{"/.hoist/config.local.toml", "/.hoist/backups/", "/.hoist/snapshots/", "/.hoist/plans/", "/.hoist/cache/", "/.hoist/pulls/"}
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
protocol = "sftp"             # ftp (tries TLS first), ftps, ftps-implicit, sftp or ssh (release folders, tasks)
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
