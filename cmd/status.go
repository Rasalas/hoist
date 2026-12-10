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
	"github.com/rasalas/hoist/internal/ui/view"
	"github.com/spf13/cobra"
)

type statusOptions struct {
	rng       rangeFlags
	trustHost bool
	porcelain bool
	offline   bool
	json      bool
}

func newStatusCmd(c *cli) *cobra.Command {
	o := &statusOptions{}
	cmd := &cobra.Command{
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
		RunE: func(cmd *cobra.Command, args []string) error { return c.runStatus(cmd, args, o) },
	}
	addPlanFlags(cmd, &o.rng)
	f := cmd.Flags()
	f.BoolVar(&o.porcelain, "porcelain", false, "tab-separated output for scripts: KIND<TAB>PATH[<TAB>NEW PATH]")
	f.BoolVar(&o.offline, "offline", false, "do not connect to read the deploy marker; use the merge-base default")
	f.BoolVar(&o.json, "json", false, "print the result as JSON")
	f.BoolVar(&o.trustHost, "trust-host-key", false, "accept and save an unknown SFTP host key")
	return cmd
}

func (c *cli) runStatus(cmd *cobra.Command, args []string, o *statusOptions) error {
	if o.json {
		c.startJSON()
	}
	pl, err := c.newPlanned(o.rng, args)
	if err != nil {
		return err
	}
	scr := &screen{c: c, quiet: true}
	if !o.json && !o.porcelain {
		scr = c.newScreen("status", projectMeta(pl.sess))
	}
	var conn []view.Part
	if pl.wantsMarker() && !o.offline {
		var err error
		conn, err = scr.withClient(pl.sess.target, o.trustHost, pl.readMarker)
		if err != nil {
			if pl.rf.since == "remote" {
				return failure(err)
			}
			term.Warn("could not read the deploy marker (" + err.Error() + "); falling back to the merge-base. --offline skips the connection.")
		}
	}
	if err := pl.build(); err != nil {
		return err
	}
	switch {
	case o.json:
		c.emitJSON(planJSON("status", pl))
	case o.porcelain:
		printPorcelain(pl.plan)
	default:
		status := offlineStatus(pl)
		if conn != nil {
			status = append(conn, markerPart(pl.marker, pl.markerRead)...)
		}
		scr.print(scr.targetCard(pl.sess, status))
		scr.print(offlineCard(pl, false, planNotes(pl, nil)))
	}
	return nil
}

// withClient connects with a spinner, runs fn and disconnects. It returns
// the login and transport for the target card.
func (s *screen) withClient(t *config.Target, trust bool, fn func(context.Context, remote.Client) error) ([]view.Part, error) {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	defer s.stop()
	c, conn, err := s.connect(ctx, t, trust)
	if err != nil {
		return nil, err
	}
	defer c.Close()
	s.spin("Reading the deploy marker")
	return connStatus(c, conn), fn(ctx, c)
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
	if pl.rf.uncommitted {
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
