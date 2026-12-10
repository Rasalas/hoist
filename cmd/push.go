package cmd

import (
	"github.com/rasalas/hoist/internal/app"
	"github.com/rasalas/hoist/internal/ui/presenter"
	"github.com/spf13/cobra"
)

type pushOptions struct {
	app.PushOptions
	confirmHost string
	json        bool
}

func newPushCmd(c *cli) *cobra.Command {
	o := &pushOptions{}
	cmd := &cobra.Command{
		Use:   "push [paths...]",
		Short: "Upload changed files to the target",
		Long: `Upload the files that changed since the base (see hoist status) to the target.

With paths and no --since, exactly those files or directories are uploaded.
With paths and --since, the changes are limited to those paths. --all uploads
every deployable file below the local root.

Before anything is uploaded, hoist downloads every server file the push would
overwrite or delete into .hoist/backups/ and compares it with the base. If a
file was changed on the server, or an added file already exists there, the
push stops (exit 3) unless --force is given.

The upload has two phases: all files go to temp names first, and only when
every upload succeeded are they renamed into place, followed by the deletes
and the deploy marker. hoist rollback undoes a push from its backup.

On a terminal hoist prints the plan and asks: enter uploads, esc cancels, and
the arrow keys open the file list to deselect files or arm deletes. Without a
terminal, staging and dev targets accept --yes; LIVE targets need a saved
plan: --plan prints and stores it with a plan id, --apply <id> runs exactly
that plan and refuses if anything changed since. Remote deletes only happen
when armed (d in the list, or --delete).

Files deployed through include patterns (vendor/, dist/) are not in git, so a
range push leaves them out. --with-includes (or include_with_ranges = true in
the target) compares them with the server and uploads the missing and changed
ones: sizes first, then the content of equal-sized files unless --fast. They
are backed up but never drift-checked. Without it, push mentions include files
whose size differs from the server.`,
		Example: `  hoist push
  hoist push --dry-run
  hoist push wp-content/themes/acme/style.css
  hoist push --since remote --delete
  hoist push --plan --json && hoist push --apply 3f9c2a1b
  hoist push -t staging --yes --json`,
		RunE: func(cmd *cobra.Command, args []string) error { return c.runPush(cmd, args, o) },
	}
	addPlanFlags(cmd, &o.Range)
	f := cmd.Flags()
	f.BoolVar(&o.Delete, "delete", false, "also delete files on the server that were deleted or renamed in git")
	f.BoolVarP(&o.DryRun, "dry-run", "n", false, "show what would happen without connecting")
	f.BoolVarP(&o.Yes, "yes", "y", false, "skip the confirmation for staging/dev targets")
	f.StringVar(&o.confirmHost, "confirm-host", "", "removed; use --plan and --apply")
	_ = f.MarkHidden("confirm-host")
	f.BoolVar(&o.TrustHost, "trust-host-key", false, "accept and save an unknown SFTP host key")
	f.BoolVar(&o.Force, "force", false, "upload even when files were changed on the server")
	f.BoolVar(&o.ShowDiff, "show-diff", false, "print a unified diff for files changed on the server")
	f.BoolVar(&o.Clean, "clean", false, "remove temp files of interrupted runs found next to the uploads")
	f.BoolVar(&o.json, "json", false, "print the result as JSON (no prompts, no TUI)")
	f.BoolVar(&o.WithIncludes, "with-includes", false, "also upload include-pattern files that differ from the server (range pushes)")
	f.BoolVar(&o.Fast, "fast", false, "with --with-includes: compare include files by size only")
	addPlanApplyFlags(cmd, &o.Plan, &o.Apply)
	return cmd
}

func (c *cli) runPush(cmd *cobra.Command, args []string, o *pushOptions) error {
	if err := confirmHostRemoved("push", o.confirmHost); err != nil {
		return err
	}
	ctx, stop := signals()
	defer stop()
	o.Paths, o.Changed = args, changedFlags(cmd)
	return c.app(presenter.Options{JSON: o.json}).Push(ctx, o.PushOptions)
}
