package cmd

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"time"

	"github.com/rasalas/hoist/internal/deploy"
	"github.com/rasalas/hoist/internal/term"
	"github.com/rasalas/hoist/internal/ui/format"
	"github.com/rasalas/hoist/internal/ui/prompt"
	"github.com/spf13/cobra"
)

var pushFlags struct {
	delete      bool
	dryRun      bool
	yes         bool
	confirmHost string
	trustHost   bool
}

var pushCmd = &cobra.Command{
	Use:   "push [paths...]",
	Short: "Upload changed files to the target",
	Long: `Upload the files that changed since REF (see hoist status) to the target.

With paths and no --since, exactly those files or directories are uploaded.
With paths and --since, the changes are limited to those paths.

hoist shows the file list and the target and asks before uploading. Targets
are LIVE unless marked env = "staging" or "dev": LIVE targets need the host
name typed (or --confirm-host HOST); others accept --yes. Remote deletes only
happen with --delete.`,
	Example: `  hoist push
  hoist push --dry-run
  hoist push wp-content/themes/acme/style.css
  hoist push --since v1.4.0 --delete --confirm-host www.example.com
  hoist push -t staging --yes`,
	RunE: runPush,
}

func init() {
	addPlanFlags(pushCmd)
	f := pushCmd.Flags()
	f.BoolVar(&pushFlags.delete, "delete", false, "also delete files on the server that were deleted or renamed in git")
	f.BoolVarP(&pushFlags.dryRun, "dry-run", "n", false, "show what would happen without connecting")
	f.BoolVarP(&pushFlags.yes, "yes", "y", false, "skip the confirmation for staging/dev targets")
	f.StringVar(&pushFlags.confirmHost, "confirm-host", "", "confirm a LIVE target by its host name, skipping the prompt")
	f.BoolVar(&pushFlags.trustHost, "trust-host-key", false, "accept and save an unknown SFTP host key")
	rootCmd.AddCommand(pushCmd)
}

func runPush(cmd *cobra.Command, args []string) error {
	pl, err := buildPlan(args)
	if err != nil {
		return err
	}
	t := pl.sess.target
	if pushFlags.confirmHost != "" && !hostMatches(pushFlags.confirmHost, t.Host) {
		return usagef("--confirm-host %q does not match the target host", pushFlags.confirmHost)
	}

	if pl.plan.Empty() {
		printHeader("push", pl)
		printPlan(pl.plan, false)
		return nil
	}
	if pushFlags.dryRun {
		printHeader("push (dry run)", pl)
		printPlan(pl.plan, pushFlags.delete)
		fmt.Fprintln(term.W, "Dry run: nothing was uploaded or deleted.")
		return nil
	}

	preconfirmed := pushFlags.confirmHost != "" || (pushFlags.yes && !t.IsLive())
	if ui.interactive && !preconfirmed {
		return runPushTUI(pl)
	}

	printHeader("push", pl)
	printPlan(pl.plan, pushFlags.delete)
	if !preconfirmed {
		if err := confirmPlain(pl); err != nil {
			return err
		}
	}
	items := append([]deploy.Item{}, pl.plan.Uploads...)
	if pushFlags.delete {
		items = append(items, pl.plan.Deletes...)
	}
	return executePlain(pl, items)
}

// confirmPlain applies the safety gates without a TUI.
func confirmPlain(pl *planned) error {
	t := pl.sess.target
	if !ui.stdinTTY {
		if t.IsLive() {
			if pushFlags.yes {
				term.Fail("refusing to upload to a LIVE target with --yes alone.")
			} else {
				term.Fail("refusing to upload to a LIVE target without confirmation.")
			}
			fmt.Fprintf(term.E, "Re-run with:\n  hoist push --confirm-host %s\n", t.Host)
			if len(pl.plan.Deletes) > 0 && !pushFlags.delete {
				fmt.Fprintf(term.E, "To also delete %d removed remote files:\n  hoist push --confirm-host %s --delete\n", len(pl.plan.Deletes), t.Host)
			}
			fmt.Fprintln(term.E, `Or mark the target env = "staging" to allow --yes.`)
			return silentExit(exitUsage)
		}
		return usagef("refusing to upload without confirmation; re-run with --yes")
	}
	if t.IsLive() {
		answer, err := prompt.Line(fmt.Sprintf("LIVE target. Type the host name (%s) to upload: ", t.Host))
		if err != nil {
			return usageErr(err)
		}
		if !hostMatches(answer, t.Host) {
			fmt.Fprintln(term.E, "Host name did not match; nothing uploaded.")
			return silentExit(exitAbort)
		}
		return nil
	}
	ok, err := prompt.YesNo(fmt.Sprintf("Upload to %s?", t.Host), false)
	if err != nil {
		return usageErr(err)
	}
	if !ok {
		fmt.Fprintln(term.E, "Aborted; nothing uploaded.")
		return silentExit(exitAbort)
	}
	return nil
}

func executePlain(pl *planned, items []deploy.Item) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	conn := newConnector(pl.sess.target, pushFlags.trustHost)
	client, err := conn.dial(ctx)
	if err != nil {
		return failure(err)
	}
	defer client.Close()
	fmt.Fprintf(term.W, "%s %s via %s, auth: %s\n\n", term.T.Styles.TextMuted.Render("connected"), pl.sess.target.Host, client.Security(), conn.AuthSource())

	st := term.T.Styles
	start := time.Now()
	n := len(items)
	results := deploy.Run(ctx, client, items, pl.sess.target.TempFile(), func(e deploy.Event) {
		prefix := fmt.Sprintf("[%d/%d]", e.Index+1, n)
		switch e.Status {
		case deploy.Done:
			detail := format.Size(e.Item.Size) + ", " + format.Duration(e.Took)
			if e.Item.Op == deploy.Delete {
				detail = format.Duration(e.Took)
			}
			fmt.Fprintf(term.W, "%s %s %-6s  %s (%s)\n", prefix, st.TextSuccess.Render("OK "), e.Item.Op, e.Item.Rel, detail)
		case deploy.Failed:
			fmt.Fprintf(term.W, "%s %s %-6s  %s — %v\n", prefix, st.TextDanger.Render("ERR"), e.Item.Op, e.Item.Rel, e.Err)
		case deploy.Skipped:
			fmt.Fprintf(term.W, "%s %s %-6s  %s (aborted)\n", prefix, st.TextWarning.Render("--"), e.Item.Op, e.Item.Rel)
		}
	})
	sum := deploy.Summarize(results)
	took := format.Duration(time.Since(start))
	fmt.Fprintln(term.W)
	switch {
	case sum.OK():
		fmt.Fprintf(term.W, "SUMMARY: %s — %d uploaded (%s), %d deleted (%s)\n", st.TextSuccess.Render("COMPLETE"), sum.Uploaded, format.Size(sum.Bytes), sum.Deleted, took)
		return nil
	case ctx.Err() != nil:
		fmt.Fprintf(term.W, "SUMMARY: %s — %d uploaded, %d deleted, %d failed, %d not attempted (%s)\n", st.TextWarning.Render("ABORTED"), sum.Uploaded, sum.Deleted, sum.Failed, sum.Skipped, took)
	default:
		fmt.Fprintf(term.W, "SUMMARY: %s — %d uploaded, %d deleted, %d failed (%s)\n", st.TextDanger.Render("PARTIAL FAILURE"), sum.Uploaded, sum.Deleted, sum.Failed, took)
	}
	if sum.Failed > 0 {
		fmt.Fprintln(term.W, "FAILED:")
		for _, r := range results {
			if r.Status == deploy.Failed {
				fmt.Fprintf(term.W, "  %-6s  %s  (%v)\n", r.Item.Op, r.Item.Rel, r.Err)
			}
		}
	}
	if ctx.Err() != nil && sum.Failed == 0 {
		return silentExit(exitAbort)
	}
	return silentExit(exitFailure)
}
