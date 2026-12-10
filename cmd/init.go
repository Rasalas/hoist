package cmd

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/rasalas/hoist/internal/config"
	"github.com/rasalas/hoist/internal/secret"
	"github.com/rasalas/hoist/internal/term"
	"github.com/rasalas/hoist/internal/ui/prompt"
	"github.com/spf13/cobra"
)

var initFlags struct {
	fromVSCode bool
	force      bool
	name       string
	env        string
	protocol   string
	host       string
	port       int
	user       string
	remoteRoot string
	password   string
}

var initCmd = &cobra.Command{
	Use:   "init",
	Short: "Create .hoist/config.toml in the current directory",
	Long: `Create .hoist/config.toml in the current directory and add
.hoist/config.local.toml, .hoist/backups/ and .hoist/snapshots/ to .gitignore.

With --from-vscode, convert .vscode/sftp.json. Plaintext passwords are not
copied: the target gets password = "keychain:hoist/<user>@<host>" and, when run
in a terminal on macOS, hoist offers to move the password into the Keychain.`,
	Example: `  hoist init --from-vscode
  hoist init --protocol sftp --host example.com --user deploy --remote-root /var/www/html
  hoist init --name staging --env staging --protocol ftps --host stage.example.com --user web`,
	Args: cobra.NoArgs,
	RunE: runInit,
}

func init() {
	f := initCmd.Flags()
	f.BoolVar(&initFlags.fromVSCode, "from-vscode", false, "convert .vscode/sftp.json")
	f.BoolVar(&initFlags.force, "force", false, "overwrite an existing .hoist/config.toml")
	f.StringVar(&initFlags.name, "name", "production", "target name")
	f.StringVar(&initFlags.env, "env", "", "live (default), staging or dev")
	f.StringVar(&initFlags.protocol, "protocol", "sftp", "ftp, ftps, ftps-implicit or sftp")
	f.StringVar(&initFlags.host, "host", "", "server host name")
	f.IntVar(&initFlags.port, "port", 0, "port (default: 22 for sftp, 21 for ftp/ftps)")
	f.StringVar(&initFlags.user, "user", "", "login name")
	f.StringVar(&initFlags.remoteRoot, "remote-root", "", "remote directory that matches the project root")
	f.StringVar(&initFlags.password, "password-ref", "", "password reference: keychain:<service>/<account>, pass://..., env:VAR")
	rootCmd.AddCommand(initCmd)
}

func runInit(cmd *cobra.Command, args []string) error {
	cwd, err := os.Getwd()
	if err != nil {
		return err
	}
	dest := filepath.Join(cwd, config.FileName)
	if _, err := os.Stat(dest); err == nil && !initFlags.force {
		return usagef("%s already exists (use --force to overwrite)", config.FileName)
	}
	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		return err
	}
	if err := ensureGitignore(cwd); err != nil {
		term.Warn("could not update .gitignore: " + err.Error())
	}
	if initFlags.fromVSCode {
		return initFromVSCode(cwd, dest)
	}
	if initFlags.host == "" || initFlags.user == "" {
		if err := os.WriteFile(dest, []byte(initTemplate), 0o644); err != nil {
			return err
		}
		term.Pass("Wrote " + config.FileName + " — fill in host, user and remote_root.")
		return nil
	}
	t := &config.Target{
		Name: initFlags.name, Env: initFlags.env, Protocol: strings.ToLower(initFlags.protocol),
		Host: initFlags.host, Port: initFlags.port, User: initFlags.user,
		RemoteRoot: initFlags.remoteRoot, Password: initFlags.password,
	}
	if t.Password == "" {
		t.Password = config.DefaultKeychainRef(t)
	}
	if err := t.Validate(); err != nil {
		return usageErr(err)
	}
	return writeConfig(dest, &config.File{Targets: map[string]*config.Target{t.Name: t}})
}

func initFromVSCode(cwd, dest string) error {
	src := filepath.Join(cwd, config.VSCodeFile)
	if _, err := os.Stat(src); err != nil {
		return usagef("%s not found in %s", config.VSCodeFile, cwd)
	}
	p, err := config.Load(cwd, src)
	if err != nil {
		return usageErr(err)
	}
	f := config.ToFile(p)

	// Offer to move plaintext passwords into the Keychain. The value never
	// touches disk outside the Keychain.
	r := secret.NewResolver(nil, term.Warn)
	for _, t := range p.Targets {
		if t.PlainPassword == "" {
			continue
		}
		ref := f.Targets[t.Name].Password
		store := false
		if runtime.GOOS == "darwin" && ui.stdinTTY {
			var err error
			if store, err = prompt.YesNo(fmt.Sprintf("Move the password for %s (%s@%s) from sftp.json into the macOS Keychain?", t.Name, t.User, t.Host), true); err != nil {
				return err
			}
		}
		if !store {
			term.Warn(fmt.Sprintf("%s: password not stored; hoist will ask for it and offer to save it on first connect", t.Name))
			continue
		}
		if err := r.StoreKeychain(context.Background(), ref, t.PlainPassword); err != nil {
			term.Warn(fmt.Sprintf("%s: %v", t.Name, err))
			continue
		}
		term.Pass(fmt.Sprintf("%s: password saved to the Keychain as %s", t.Name, ref))
	}
	if err := writeConfig(dest, f); err != nil {
		return err
	}
	for _, t := range p.Targets {
		if t.PlainPassword != "" {
			term.Info("Remove the plaintext \"password\" from " + config.VSCodeFile + " once hoist works for you.")
			break
		}
	}
	return nil
}

func writeConfig(dest string, f *config.File) error {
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
	names := make([]string, 0, len(f.Targets))
	for n := range f.Targets {
		names = append(names, n)
	}
	term.Pass(fmt.Sprintf("Wrote %s with %d %s", config.FileName, len(names), plural(len(names), "target")))
	return nil
}

// gitignoreEntries keep personal overrides, backups and snapshots out of the repository.
var gitignoreEntries = []string{"/.hoist/config.local.toml", "/.hoist/backups/", "/.hoist/snapshots/"}

// ensureGitignore appends the entries that .gitignore does not list yet.
func ensureGitignore(dir string) error {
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
	for _, e := range gitignoreEntries {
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
	b.WriteString("# hoist: personal overrides, deploy backups and snapshots\n")
	for _, e := range add {
		b.WriteString(e + "\n")
	}
	if err := os.WriteFile(p, []byte(b.String()), 0o644); err != nil {
		return err
	}
	term.Info("Added " + strings.Join(add, ", ") + " to .gitignore")
	return nil
}

const initTemplate = `# hoist deploy targets. See https://github.com/rasalas/hoist#configuration
# Passwords are references only: keychain:<service>/<account>, pass://<vault>/<item>/<field> or env:VAR.
# Personal overrides go in .hoist/config.local.toml (gitignored).

# default = "production"

[targets.production]
# env = "live"                # live (default), staging or dev; LIVE needs the host typed to confirm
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
