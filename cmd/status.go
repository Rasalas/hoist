package cmd

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"strings"

	"github.com/rasalas/hoist/internal/config"
	"github.com/rasalas/hoist/internal/deploy"
	"github.com/rasalas/hoist/internal/gitdiff"
	"github.com/rasalas/hoist/internal/remote"
	"github.com/rasalas/hoist/internal/term"
	"github.com/rasalas/hoist/internal/ui/format"
	"github.com/spf13/cobra"
)

var statusFlags struct {
	porcelain bool
	offline   bool
	json      bool
}

var statusCmd = &cobra.Command{
	Use:   "status [paths...]",
	Short: "List files that changed since the deployed commit or a git ref",
	Long: `List added, modified, deleted and renamed files between the base and HEAD,
after applying ignore rules.

The base is the commit in the server's deploy marker (.hoist/deployed.json)
when there is one, so status connects to read it. Without a marker it is the
merge-base with origin/main or origin/master (falling back to local main or
master). --since, --since-date and --offline skip the connection.`,
	Example: `  hoist status
  hoist status --since v1.4.0
  hoist status --since-date 2026-11-01
  hoist status --uncommitted
  hoist status --porcelain | cut -f2`,
	RunE: runStatus,
}

func init() {
	addPlanFlags(statusCmd)
	f := statusCmd.Flags()
	f.BoolVar(&statusFlags.porcelain, "porcelain", false, "tab-separated output for scripts: KIND<TAB>PATH[<TAB>NEW PATH]")
	f.BoolVar(&statusFlags.offline, "offline", false, "do not connect to read the deploy marker; use the merge-base default")
	f.BoolVar(&statusFlags.json, "json", false, "print the result as JSON")
	f.BoolVar(&remoteFlags.trustHost, "trust-host-key", false, "accept and save an unknown SFTP host key")
	rootCmd.AddCommand(statusCmd)
}

func runStatus(cmd *cobra.Command, args []string) error {
	if statusFlags.json {
		startJSON()
	}
	pl, err := newPlanned(args)
	if err != nil {
		return err
	}
	if pl.wantsMarker() && !statusFlags.offline {
		err := withClient(pl.sess.target, remoteFlags.trustHost, pl.readMarker)
		if err != nil {
			if planFlags.since == "remote" {
				return failure(err)
			}
			term.Warn("could not read the deploy marker (" + err.Error() + "); falling back to the merge-base. --offline skips the connection.")
		}
	}
	if err := pl.build(); err != nil {
		return err
	}
	switch {
	case statusFlags.json:
		emitJSON(planJSON("status", pl))
	case statusFlags.porcelain:
		printPorcelain(pl.plan)
	default:
		printHeader("status", pl)
		printPlan(pl.plan, false)
	}
	return nil
}

// withClient connects, runs fn and disconnects.
func withClient(t *config.Target, trust bool, fn func(remote.Client) error) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	c, err := newConnector(t, trust).dial(ctx)
	if err != nil {
		return err
	}
	defer c.Close()
	return fn(c)
}

func printPorcelain(p deploy.Plan) {
	for _, it := range p.Uploads {
		if it.Kind == gitdiff.Renamed && it.OldRel != "" {
			fmt.Fprintf(term.W, "R\t%s\t%s\n", it.OldRel, it.Rel)
			continue
		}
		fmt.Fprintf(term.W, "%s\t%s\n", it.Kind, it.Rel)
	}
	for _, it := range p.Deletes {
		fmt.Fprintf(term.W, "D\t%s\n", it.Rel)
	}
}

// rangeLabel describes the base and range in one line.
func rangeLabel(pl *planned) string {
	r := pl.rng
	switch pl.mode {
	case modePaths:
		return "explicit paths"
	case modeAll:
		return "all files below the local root"
	}
	what := "HEAD"
	if planFlags.uncommitted {
		what = "uncommitted"
	}
	n := fmt.Sprintf("%d %s", r.Commits, plural(r.Commits, "commit"))
	switch pl.mode {
	case modeMarker:
		return fmt.Sprintf("%s..%s (%s since the deployed commit)", gitdiff.Short(r.Base), what, n)
	case modeDate:
		return fmt.Sprintf("%s..%s (%s; last commit %s: %s)", gitdiff.Short(r.Base), what, n, r.BaseRef, pl.repo.Describe(r.Base))
	}
	return fmt.Sprintf("%s..%s (%s, merge-base %s)", r.BaseRef, what, n, gitdiff.Short(r.Base))
}

// printHeader prints the target block shared by status, push and dry runs.
func printHeader(title string, pl *planned) {
	st := term.T.Styles
	t := pl.sess.target
	badge := st.BadgeStaging.Render(envLabel(t))
	if t.IsLive() {
		badge = st.BadgeLive.Render(envLabel(t))
	}
	if term.T.Plain {
		badge = envLabel(t)
	}
	label := func(s string) string { return st.TextMuted.Render(fmt.Sprintf("%-9s", s)) }
	fmt.Fprintf(term.W, "%s\n", st.AppTitle.Render("hoist "+title))
	url := t.URL()
	if t.Protocol == "ftp" {
		url += "  " + st.TextWarning.Render("(TLS attempted, plaintext fallback)")
	}
	fmt.Fprintf(term.W, "%s %s  %s\n", label("target:"), badge, url)
	fmt.Fprintf(term.W, "%s %s (%s)\n", label("config:"), t.Name, pl.sess.project.Source)
	fmt.Fprintf(term.W, "%s %s\n", label("auth:"), authLabel(t))
	switch {
	case pl.marker != nil:
		fmt.Fprintf(term.W, "%s %s, %s\n", label("deployed:"), gitdiff.Short(pl.marker.Commit), markerSummary(pl.marker))
	case pl.markerRead:
		fmt.Fprintf(term.W, "%s no deploy marker on the server yet\n", label("deployed:"))
	case pl.mode == modeMergeBase:
		fmt.Fprintf(term.W, "%s not checked (offline); a deploy marker on the server would change the base\n", label("deployed:"))
	}
	fmt.Fprintf(term.W, "%s %s\n", label("range:"), rangeLabel(pl))
	if len(pl.dirty) > 0 {
		fmt.Fprintf(term.W, "%s %d uncommitted local files not included (use --uncommitted)\n", label("notice:"), len(pl.dirty))
	}
	if pl.dirtyPlanned > 0 {
		fmt.Fprintf(term.W, "%s %d planned files have uncommitted edits; the working-tree version is uploaded\n", label("notice:"), pl.dirtyPlanned)
	}
	fmt.Fprintln(term.W)
}

func kindStyle(k gitdiff.Kind) string {
	st := term.T.Styles
	switch k {
	case gitdiff.Added:
		return st.DiffAdd.Render("A")
	case gitdiff.Deleted:
		return st.DiffDelete.Render("D")
	case gitdiff.Renamed:
		return st.DiffRename.Render("R")
	default:
		return st.DiffModify.Render("M")
	}
}

func printPlan(p deploy.Plan, deleteArmed bool) {
	st := term.T.Styles
	if p.Empty() {
		fmt.Fprintln(term.W, "Nothing to hoist.")
		printSkipped(p)
		return
	}
	width := 40
	for _, it := range p.Uploads {
		if n := len(displayPath(it)); n > width {
			width = n
		}
	}
	var git, inc deploy.Plan
	for _, it := range p.Uploads {
		if it.Include {
			inc.Uploads = append(inc.Uploads, it)
		} else {
			git.Uploads = append(git.Uploads, it)
		}
	}
	for _, g := range []struct {
		title string
		p     deploy.Plan
	}{{"UPLOAD (%d %s, %s):", git}, {"INCLUDE FILES (%d %s, %s; not in git, not drift-checked):", inc}} {
		n := len(g.p.Uploads)
		if n == 0 {
			continue
		}
		fmt.Fprintln(term.W, st.SectionHeader.Render(fmt.Sprintf(g.title, n, plural(n, "file"), format.Size(g.p.UploadBytes()))))
		for _, it := range g.p.Uploads {
			fmt.Fprintf(term.W, "  %s  %-*s  %9s\n", kindStyle(it.Kind), width, displayPath(it), format.Size(it.Size))
		}
		fmt.Fprintln(term.W)
	}
	if len(p.Deletes) > 0 {
		head := fmt.Sprintf("REMOTE DELETES (%d %s, excluded by default — pass --delete to include):", len(p.Deletes), plural(len(p.Deletes), "file"))
		if deleteArmed {
			head = fmt.Sprintf("REMOTE DELETES (%d %s, ARMED):", len(p.Deletes), plural(len(p.Deletes), "file"))
		}
		fmt.Fprintln(term.W, st.SectionHeader.Render(head))
		for _, it := range p.Deletes {
			fmt.Fprintf(term.W, "  %s  %s\n", kindStyle(it.Kind), it.Rel)
		}
		fmt.Fprintln(term.W)
	}
	printSkipped(p)
}

func printSkipped(p deploy.Plan) {
	if len(p.Skipped) == 0 {
		return
	}
	fmt.Fprintln(term.W, term.T.Styles.SectionHeader.Render(fmt.Sprintf("SKIPPED (%d):", len(p.Skipped))))
	for _, s := range p.Skipped {
		fmt.Fprintf(term.W, "  %s  %s\n", s.Path, term.T.Styles.TextMuted.Render("("+s.Reason+")"))
	}
	fmt.Fprintln(term.W)
}

func displayPath(it deploy.Item) string {
	if it.Kind == gitdiff.Renamed && it.OldRel != "" {
		return it.OldRel + " -> " + it.Rel
	}
	return it.Rel
}

// plural picks the singular or plural form; with one form it appends "s".
func plural(n int, forms ...string) string {
	if n == 1 {
		return forms[0]
	}
	if len(forms) > 1 {
		return forms[1]
	}
	return forms[0] + "s"
}

// hostMatches compares a typed hostname with the target host.
func hostMatches(typed, host string) bool {
	return strings.EqualFold(strings.TrimSpace(typed), host)
}
