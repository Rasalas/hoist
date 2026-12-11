package cmd

import (
	"github.com/rasalas/hoist/internal/app"
	"github.com/spf13/cobra"
)

type initOptions struct{ app.InitOptions }

func newInitCmd(c *cli) *cobra.Command {
	o := &initOptions{}
	cmd := &cobra.Command{
		Use:   "init",
		Short: "Create .hoist/config.toml in the current directory",
		Long: `Create .hoist/config.toml in the current directory and add
.hoist/config.local.toml, .hoist/backups/, .hoist/snapshots/, .hoist/plans/ and
.hoist/cache/ to .gitignore.

On a terminal without --host and --user (or without --remote-root), hoist asks
for the connection details, connects, and lets you choose the remote folder in
the remote picker, starting at / (or the login folder when / cannot be listed);
n creates a missing folder, backed up so hoist rollback removes it again.

With protocol ssh, user may stay empty (~/.ssh/config, then your login name),
host may be a Host alias from ~/.ssh/config, and hoist asks for a password
only when key or agent logins fail. The target deploys release folders; hoist
suggests shared paths and public_dir for Laravel (artisan) and WordPress
(wp-config.php, wp-content).

With --from-vscode, convert .vscode/sftp.json, connectTimeout, sshConfigPath,
agent, interactiveAuth and hop (as [[targets.X.jump]]) included. Plaintext
passwords are not copied: the target and each jump host get
password = "keychain:hoist/<user>@<host>" and, in a terminal, hoist offers to
move the password into the system's credential store. hoist lists the fields
it ignores on purpose (uploadOnSave, watcher, …) and warns about those it does
not honor (filePerm, dirPerm, algorithms).`,
		Example: `  hoist init --from-vscode
  hoist init --protocol sftp --host example.com --user deploy --remote-root /var/www/html
  hoist init --name staging --env staging --protocol ftps --host stage.example.com --user web
  hoist init --protocol ssh --host myserver --remote-root apps/shop`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error { return c.runInit(cmd, args, o) },
	}
	f := cmd.Flags()
	f.BoolVar(&o.FromVSCode, "from-vscode", false, "convert .vscode/sftp.json")
	f.BoolVar(&o.Force, "force", false, "overwrite an existing .hoist/config.toml")
	f.StringVar(&o.Name, "name", "production", "target name")
	f.StringVar(&o.Env, "env", "", "live (default), staging or dev")
	f.StringVar(&o.Protocol, "protocol", "sftp", "ftp, ftps, ftps-implicit, sftp or ssh")
	f.StringVar(&o.Host, "host", "", "server host name")
	f.IntVar(&o.Port, "port", 0, "port (default: 22 for sftp, 21 for ftp/ftps)")
	f.StringVar(&o.User, "user", "", "login name")
	f.StringVar(&o.RemoteRoot, "remote-root", "", "remote directory that matches the project root")
	f.StringVar(&o.Password, "password-ref", "", "password reference: keychain:<service>/<account>, pass://..., env:VAR")
	return cmd
}

func (c *cli) runInit(cmd *cobra.Command, args []string, o *initOptions) error {
	ctx, stop := c.signals()
	defer stop()
	return c.human().Init(ctx, o.InitOptions)
}
