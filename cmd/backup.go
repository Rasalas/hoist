package cmd

import (
	"syscall"

	"github.com/rasalas/hoist/internal/app"
	"github.com/rasalas/hoist/internal/ui/presenter"
	"github.com/spf13/cobra"
)

type backupOptions struct {
	app.BackupOptions
	json bool
}

func newBackupCmd(c *cli) *cobra.Command {
	o := &backupOptions{}
	cmd := &cobra.Command{
		Use:   "backup [paths...]",
		Short: "Copy the server's files into a local snapshot",
		Long: `Copy every file below the target's remote root (or only the given paths,
relative to it) into .hoist/snapshots/<UTC time>-<target>/. A manifest.json
records the target, the time, the deploy marker on the server and, per file,
its size, modification time, permissions and SHA-256. hoist restore puts a
snapshot back.

Snapshots are incremental: a file whose size and modification time match the
previous snapshot of the target is hard-linked from there (copied when the
folder is on another volume) instead of downloaded. --full downloads
everything. FTP servers that report times only to the minute can hide a
same-size change made within that minute; use --full when that matters.

hoist's own files (.hoist/ folders, temp files of interrupted runs) are left
out, and so are symlinks. The project's ignore rules do not apply; use
--exclude (gitignore syntax, relative to the remote root) to skip folders such
as caches. Files are copied over --jobs connections in parallel.

If files fail to copy, the snapshot is kept, marked incomplete, and hoist exits
with 1. Snapshots contain the server's secrets (.env, config files): the folder
is readable by your user only and has a .gitignore that ignores everything.

On a release target the snapshot holds shared/ (the data that outlives
releases), the deploy marker and the id of the live release; releases
themselves stay on the server and hoist rollback switches between them.
--with-release copies the live release's folder too.`,
		Example: `  hoist backup
  hoist backup --exclude /wp-content/cache/ --exclude '*.log'
  hoist backup wp-content/uploads --jobs 8
  hoist backup --archive --to ~/Backups/example
  hoist backup --list
  hoist backup --prune --keep 5
  hoist backup --with-release`,
		RunE: func(cmd *cobra.Command, args []string) error { return c.runBackup(cmd, args, o) },
	}
	f := cmd.Flags()
	f.StringVar(&o.To, "to", "", "snapshot folder (default: .hoist/snapshots in the project)")
	f.StringArrayVar(&o.Excludes, "exclude", nil, "leave out paths matching this gitignore-style pattern (repeatable)")
	f.BoolVar(&o.Full, "full", false, "download every file instead of reusing unchanged ones from the previous snapshot")
	f.IntVarP(&o.Jobs, "jobs", "j", 4, "parallel connections")
	f.BoolVar(&o.Archive, "archive", false, "store the snapshot as <id>.tar.gz")
	f.BoolVar(&o.WithRelease, "with-release", false, "release targets: copy the live release folder as well as shared/")
	f.BoolVar(&o.List, "list", false, "list snapshots instead of taking one")
	f.BoolVar(&o.Prune, "prune", false, "remove old snapshots of the target (with --keep)")
	f.IntVar(&o.Keep, "keep", 0, "with --prune: complete snapshots to keep")
	f.BoolVar(&o.json, "json", false, "print the result as JSON (no TUI)")
	f.BoolVar(&o.TrustHost, "trust-host-key", false, "accept and save an unknown SFTP host key")
	return cmd
}

func (c *cli) runBackup(cmd *cobra.Command, args []string, o *backupOptions) error {
	ctx, stop := signals(syscall.SIGTERM)
	defer stop()
	o.Paths = args
	return c.app(presenter.Options{JSON: o.json}).Backup(ctx, o.BackupOptions)
}
