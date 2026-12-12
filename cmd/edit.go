package cmd

import (
	"github.com/rasalas/hoist/internal/app"
	"github.com/spf13/cobra"
)

type editOptions struct {
	app.EditOptions
	confirmHost string
}

func newEditCmd(c *cli) *cobra.Command {
	o := &editOptions{}
	cmd := &cobra.Command{
		Use:   "edit <remote-path>",
		Short: "Edit one server file in your editor and upload it with a backup",
		Long: `Download one file from the target, open it in your editor and, once you
close the editor, show the changes and upload them. The path is relative to
the remote root unless it starts with a slash.

The editor is $VISUAL, else $EDITOR, else "code --wait" when VS Code is on
PATH, else vi. The file lives in a private temp folder (hoist-edit-*) that is
removed when hoist exits.

Before uploading, hoist downloads the server file again. If it changed since
you started editing, nothing is uploaded (exit 3) and your edited copy is kept
so you can merge. The upload is backed up in .hoist/backups like a push, so
hoist rollback undoes it; the deploy marker does not move.

Uploading is confirmed like a push in the action row (enter uploads, e opens
the editor again, esc cancels); staging and dev targets accept --yes. hoist
edit needs a terminal and has no --json or --plan mode. Without a path it
opens the remote file picker. Directories, binary files, files above --max-size and
files below .hoist/ are refused.

A file with unresolved conflict markers is not uploaded either: e opens the
editor again, and without the action row (--yes, plain terminals) hoist keeps
the edited copy and exits with 2. --allow-conflict-markers uploads it anyway.

--from <local file> starts the editor with that file's content instead of the
server's, e.g. .env.example for a new .env; the server file may not exist yet.
Without --from, files that do not exist yet are refused.

On a release target, shared paths are edited in shared/ (hoist edit .env
writes shared/.env); files of a release never change after a push and are
refused (exit 2).`,
		Example: `  hoist edit .htaccess
  hoist edit
  hoist edit wp-config.php
  hoist edit /etc/php/conf.d/custom.ini
  hoist edit .env --from .env.example
  VISUAL="nano" hoist edit -t staging robots.txt --yes`,
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error { return c.runEdit(cmd, args, o) },
	}
	f := cmd.Flags()
	f.StringVar(&o.MaxSize, "max-size", app.DefaultMaxEditSize, "refuse files larger than this (e.g. 512K, 5MiB)")
	f.BoolVarP(&o.Yes, "yes", "y", false, "skip the confirmation for staging/dev targets")
	f.BoolVar(&o.AllowConflicts, "allow-conflict-markers", false, "upload the file although it contains unresolved conflict markers")
	f.StringVar(&o.From, "from", "", "start the editor with this local file; creates the server file when it does not exist")
	f.StringVar(&o.confirmHost, "confirm-host", "", "removed; confirm in the action row")
	_ = f.MarkHidden("confirm-host")
	f.BoolVar(&o.TrustHost, "trust-host-key", false, "accept and save an unknown SFTP host key")
	return cmd
}

func (c *cli) runEdit(cmd *cobra.Command, args []string, o *editOptions) error {
	if o.confirmHost != "" {
		return usagef("--confirm-host was removed: hoist no longer asks for the host name; confirm in the action row (staging and dev also accept --yes)")
	}
	ctx, stop := c.signals()
	defer stop()
	if len(args) == 1 {
		o.Path = args[0]
	}
	return c.human().Edit(ctx, o.EditOptions)
}
