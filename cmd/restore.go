package cmd

import (
	"syscall"

	"github.com/rasalas/hoist/internal/app"
	"github.com/rasalas/hoist/internal/ui/presenter"
	"github.com/spf13/cobra"
)

type restoreOptions struct {
	app.RestoreOptions
	confirmHost string
	json        bool
}

func newRestoreCmd(c *cli) *cobra.Command {
	o := &restoreOptions{}
	cmd := &cobra.Command{
		Use:   "restore [snapshot-id] [paths...]",
		Short: "Put the server back to a snapshot taken with hoist backup",
		Long: `Upload the files of a snapshot that are missing on the server or differ
from it. Without an id, hoist uses the newest complete snapshot of the target.
Paths (relative to the remote root) limit the restore to those files or
folders.

hoist compares sizes first and then the content of equal-sized files (--fast
compares sizes only). With --delete, server files that are not in the snapshot
become delete candidates; --exclude patterns, the snapshot's own excludes and
.hoist/ are never deleted.

The restore runs like a push: review, confirmation (without a terminal, LIVE
targets need --plan and --apply), a backup of every server file it replaces or deletes,
and the two-phase upload, so hoist rollback undoes it. A full restore (no paths,
no --exclude, every file selected) also puts back the deploy marker the server
had when the snapshot was taken, or removes it if there was none; a partial
restore leaves the marker alone.

--dry-run connects to compare the snapshot with the server, but changes
nothing. Snapshots stored with --archive are unpacked into a temporary folder
first.`,
		Example: `  hoist restore --dry-run
  hoist restore
  hoist restore 20261210T093000Z-production wp-content/themes
  hoist restore --plan && hoist restore --apply 3f9c2a1b
  hoist restore --delete -t staging --yes
  hoist restore --json --yes -t staging`,
		RunE: func(cmd *cobra.Command, args []string) error { return c.runRestore(cmd, args, o) },
	}
	f := cmd.Flags()
	f.StringVar(&o.From, "from", "", "snapshot folder (default: .hoist/snapshots in the project)")
	f.StringArrayVar(&o.Excludes, "exclude", nil, "leave paths matching this gitignore-style pattern alone (repeatable)")
	f.BoolVar(&o.Delete, "delete", false, "also delete server files that are not in the snapshot")
	f.BoolVar(&o.Fast, "fast", false, "compare by size only")
	f.BoolVarP(&o.DryRun, "dry-run", "n", false, "compare and show the plan without changing anything (connects)")
	f.BoolVarP(&o.Yes, "yes", "y", false, "skip the confirmation for staging/dev targets")
	f.StringVar(&o.confirmHost, "confirm-host", "", "removed; use --plan and --apply")
	_ = f.MarkHidden("confirm-host")
	f.BoolVar(&o.TrustHost, "trust-host-key", false, "accept and save an unknown SFTP host key")
	f.BoolVar(&o.json, "json", false, "print the result as JSON (no prompts, no TUI)")
	addPlanApplyFlags(cmd, &o.Plan, &o.Apply)
	return cmd
}

func (c *cli) runRestore(cmd *cobra.Command, args []string, o *restoreOptions) error {
	if err := confirmHostRemoved("restore", o.confirmHost); err != nil {
		return err
	}
	ctx, stop := signals(syscall.SIGTERM)
	defer stop()
	o.Args, o.Changed = args, changedFlags(cmd, "from")
	return c.app(presenter.Options{JSON: o.json}).Restore(ctx, o.RestoreOptions)
}
