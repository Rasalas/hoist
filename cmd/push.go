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

Files deployed through include patterns (vendor/, dist/) are not in git. A
range push or --all compares them with the include manifest that hoist keeps on the
server (.hoist/includes.json): unchanged folders are skipped without listing
them, changed files join the run, and files hoist uploaded that are gone
locally become delete candidates. Without a manifest yet, push compares them
with the server's files once (sizes, then content unless --fast) and records
the manifest. --no-includes leaves include files out of range pushes; --all
then uploads them without the comparison.

Risky files (database dumps, .env files, archives, logs, keys, tests/; see
README) are marked in the plan. On LIVE targets they start deselected: r in
the review selects them (space selects one; folders never do), --allow-risky
keeps them selected (also in --plan).

A push that deletes unusually many files (more than max_deletes, default 50,
or max_deletes_percent of the target's files, default 20) needs one more
step: m in the review, or --allow-mass-delete. --yes, --plan and --apply
refuse such a run without the flag; --force does not replace it.

A file with unresolved conflict markers (<<<<<<<, =======, >>>>>>>) is never
uploaded: the push stops (exit 2) until the file is resolved or deselected in
the review. --allow-conflict-markers uploads it anyway (also in --plan), and
allow_conflict_markers in the config names files that contain such markers on
purpose, like a page about git. --force does not replace either.`,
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
	f.BoolVar(&o.NoIncludes, "no-includes", false, "leave include-pattern files out of range pushes")
	f.BoolVar(&o.WithIncludes, "with-includes", false, "accepted for old scripts; include files are checked by default")
	_ = f.MarkHidden("with-includes")
	f.BoolVar(&o.Fast, "fast", false, "without an include manifest: compare include files by size only")
	f.BoolVar(&o.NoCache, "no-cache", false, "release targets: build without the kept composer/npm caches")
	f.BoolVar(&o.AllowRisky, "allow-risky", false, "keep risky files (dumps, .env, archives, keys) selected on LIVE targets")
	f.BoolVar(&o.AllowMassDelete, "allow-mass-delete", false, "confirm more deletes than the target's max_deletes limits (also in --plan)")
	f.BoolVar(&o.AllowConflicts, "allow-conflict-markers", false, "upload files that contain unresolved conflict markers (also in --plan)")
	addPlanApplyFlags(cmd, &o.Plan, &o.Apply)
	return cmd
}

func (c *cli) runPush(cmd *cobra.Command, args []string, o *pushOptions) error {
	if err := confirmHostRemoved("push", o.confirmHost); err != nil {
		return err
	}
	ctx, stop := c.signals()
	defer stop()
	o.Paths, o.Changed = args, changedFlags(cmd)
	return c.app(presenter.Options{JSON: o.json}).Push(ctx, o.PushOptions)
}
