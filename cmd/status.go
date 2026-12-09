package cmd

import (
	"fmt"
	"path/filepath"
	"strings"

	"github.com/rasalas/hoist/internal/deploy"
	"github.com/rasalas/hoist/internal/gitdiff"
	"github.com/rasalas/hoist/internal/term"
	"github.com/rasalas/hoist/internal/ui/format"
	"github.com/spf13/cobra"
)

var planFlags struct {
	since       string
	uncommitted bool
}

var statusFlags struct {
	porcelain bool
}

var statusCmd = &cobra.Command{
	Use:   "status [paths...]",
	Short: "List files that changed since a git ref",
	Long: `List added, modified, deleted and renamed files between REF and HEAD,
after applying ignore rules. REF defaults to the merge-base with origin/main or
origin/master (falling back to local main or master).`,
	Example: `  hoist status
  hoist status --since v1.4.0
  hoist status --uncommitted
  hoist status --porcelain | cut -f2`,
	RunE: runStatus,
}

func init() {
	addPlanFlags(statusCmd)
	statusCmd.Flags().BoolVar(&statusFlags.porcelain, "porcelain", false, "tab-separated output for scripts: KIND<TAB>PATH[<TAB>NEW PATH]")
	rootCmd.AddCommand(statusCmd)
}

func addPlanFlags(c *cobra.Command) {
	c.Flags().StringVar(&planFlags.since, "since", "", "git ref to compare HEAD with (default: merge-base with origin/main or origin/master)")
	c.Flags().BoolVarP(&planFlags.uncommitted, "uncommitted", "u", false, "include staged, unstaged and untracked files")
}

// planned is a plan plus the context needed to describe it.
type planned struct {
	sess   *session
	plan   deploy.Plan
	mapper *deploy.Mapper
	rng    *gitdiff.Range // nil when uploading explicit paths only
	dirty  []string       // uncommitted paths that are not part of the plan's source
	// dirtyPlanned counts planned uploads whose working-tree copy differs from HEAD.
	dirtyPlanned int
}

func buildPlan(paths []string) (*planned, error) {
	s, err := loadSession()
	if err != nil {
		return nil, err
	}
	m, err := deploy.NewMapper(s.project.Root, s.target)
	if err != nil {
		return nil, usageErr(err)
	}
	out := &planned{sess: s, mapper: m}

	if len(paths) > 0 && planFlags.since == "" && !planFlags.uncommitted {
		p, err := m.FromPaths(paths)
		if err != nil {
			return nil, usageErr(err)
		}
		out.plan = p
		return out, nil
	}

	repo, err := gitdiff.Open(s.project.Root)
	if err != nil {
		return nil, usageErr(err)
	}
	rng, err := repo.Resolve(planFlags.since)
	if err != nil {
		return nil, usageErr(err)
	}
	changes, err := repo.Changes(rng, planFlags.uncommitted)
	if err != nil {
		return nil, usageErr(err)
	}
	out.rng = &rng
	out.plan = m.FromChanges(repo.Root, changes)
	if len(paths) > 0 {
		if out.plan, err = m.Restrict(out.plan, paths); err != nil {
			return nil, usageErr(err)
		}
	}
	if dirty, err := repo.Dirty(); err == nil {
		inPlan := map[string]bool{}
		for _, it := range out.plan.Uploads {
			inPlan[filepath.Join(m.LocalDir, filepath.FromSlash(it.Rel))] = true
		}
		for _, d := range dirty {
			if inPlan[filepath.Join(repo.Root, filepath.FromSlash(d))] {
				out.dirtyPlanned++
			} else if !planFlags.uncommitted {
				out.dirty = append(out.dirty, d)
			}
		}
	}
	return out, nil
}

func runStatus(cmd *cobra.Command, args []string) error {
	pl, err := buildPlan(args)
	if err != nil {
		return err
	}
	if statusFlags.porcelain {
		printPorcelain(pl.plan)
		return nil
	}
	printHeader("status", pl)
	printPlan(pl.plan, false)
	return nil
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
	label := func(s string) string { return st.TextMuted.Render(fmt.Sprintf("%-8s", s)) }
	fmt.Fprintf(term.W, "%s\n", st.AppTitle.Render("hoist "+title))
	url := t.URL()
	if t.Protocol == "ftp" {
		url += "  " + st.TextWarning.Render("(TLS attempted, plaintext fallback)")
	}
	fmt.Fprintf(term.W, "%s %s  %s\n", label("target:"), badge, url)
	fmt.Fprintf(term.W, "%s %s (%s)\n", label("config:"), t.Name, pl.sess.project.Source)
	fmt.Fprintf(term.W, "%s %s\n", label("auth:"), authLabel(t))
	if pl.rng != nil {
		r := pl.rng
		what := "uncommitted"
		if !planFlags.uncommitted {
			what = "HEAD"
		}
		fmt.Fprintf(term.W, "%s %s..%s (%d %s, merge-base %s)\n", label("range:"), r.BaseRef, what, r.Commits, plural(r.Commits, "commit"), gitdiff.Short(r.Base))
	} else {
		fmt.Fprintf(term.W, "%s explicit paths\n", label("range:"))
	}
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
	if len(p.Uploads) > 0 {
		fmt.Fprintln(term.W, st.SectionHeader.Render(fmt.Sprintf("UPLOAD (%d %s, %s):", len(p.Uploads), plural(len(p.Uploads), "file"), format.Size(p.UploadBytes()))))
		for _, it := range p.Uploads {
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
