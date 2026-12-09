package cmd

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"strings"

	"github.com/rasalas/hoist/internal/deploy"
	"github.com/rasalas/hoist/internal/gitdiff"
	"github.com/rasalas/hoist/internal/remote"
	"github.com/rasalas/hoist/internal/term"
	"github.com/rasalas/hoist/internal/ui/format"
	"github.com/spf13/cobra"
)

var verifyFlags struct {
	ref       string
	extra     bool
	fast      bool
	json      bool
	trustHost bool
}

var verifyCmd = &cobra.Command{
	Use:   "verify [paths...]",
	Short: "Check that the server has the files of HEAD",
	Long: `Compare the server with the committed files at HEAD (or --ref) and report
files that are missing or differ. Files deployed through include patterns are
compared with the working tree, since git has no copy of them.

Without arguments every deployable file is checked. --since and --since-date
check only the files changed in that range, including that deleted files are
gone. Paths limit the check to those files and directories.

Sizes are compared first; files of equal size are downloaded and compared by
content unless --fast is given. --extra also lists files that exist only on
the server, skipping ignored directories and .hoist/.

Exit code 0 means everything matches, 3 means a difference was found.`,
	Example: `  hoist verify
  hoist verify --fast --extra
  hoist verify --since remote
  hoist verify wp-content/themes/shop
  hoist verify -t staging --json`,
	RunE: runVerify,
}

func init() {
	f := verifyCmd.Flags()
	f.StringVar(&planFlags.since, "since", "", "check only files changed since this ref (\"remote\" for the deploy marker)")
	f.StringVar(&planFlags.sinceDate, "since-date", "", "check only files changed since the last commit before DATE")
	f.StringVar(&verifyFlags.ref, "ref", "", "commit to compare with (default HEAD)")
	f.BoolVar(&verifyFlags.extra, "extra", false, "also list files that exist only on the server")
	f.BoolVar(&verifyFlags.fast, "fast", false, "compare sizes only, without downloading")
	f.BoolVar(&verifyFlags.json, "json", false, "print the result as JSON")
	f.BoolVar(&verifyFlags.trustHost, "trust-host-key", false, "accept and save an unknown SFTP host key")
	rootCmd.AddCommand(verifyCmd)
}

type jsonVerify struct {
	Schema    int            `json:"schema"`
	Command   string         `json:"command"`
	Target    jsonTarget     `json:"target"`
	Ref       string         `json:"ref"`
	Commit    string         `json:"commit,omitempty"`
	Scope     string         `json:"scope"` // all, range, paths
	Base      *jsonBase      `json:"base,omitempty"`
	Fast      bool           `json:"fast"`
	Checked   int            `json:"checked"`
	Result    string         `json:"result"` // match, mismatch, error
	ExitCode  int            `json:"exit_code"`
	Problems  []deploy.Check `json:"problems"`
	Extra     []deploy.Check `json:"extra"`
	ExtraDone bool           `json:"extra_checked"`
	Error     string         `json:"error,omitempty"`
}

func runVerify(cmd *cobra.Command, args []string) error {
	if verifyFlags.json {
		startJSON()
	}
	ranged := planFlags.since != "" || planFlags.sinceDate != ""
	if ranged && verifyFlags.ref != "" {
		return usagef("--since and --since-date always end at HEAD; --ref does not combine with them")
	}
	if ranged && verifyFlags.extra {
		return usagef("--extra looks at whole directories; use it without --since")
	}
	pl, err := newPlanned(args)
	if err != nil {
		return err
	}
	t := pl.sess.target
	rep := jsonVerify{Schema: jsonSchema, Command: "verify", Target: targetJSON(t), Fast: verifyFlags.fast,
		Problems: []deploy.Check{}, Extra: []deploy.Check{}, Scope: "all"}
	fail := func(err error) error {
		rep.Result, rep.Error = "error", err.Error()
		if jsonW != nil {
			rep.ExitCode = exitFailure
			if ee, ok := err.(*exitError); ok {
				rep.ExitCode = ee.code
			}
			emitJSON(rep)
		}
		return err
	}

	ref := verifyFlags.ref
	if ref == "" {
		ref = "HEAD"
	}
	rep.Ref = ref
	commit := ""
	if pl.repo != nil {
		rg, err := pl.repo.ResolveExact(ref, ref)
		if err != nil {
			return fail(usageErr(err))
		}
		commit = rg.Head
	} else if len(args) == 0 || verifyFlags.ref != "" {
		return fail(usagef("not a git repository; pass the paths to verify"))
	}
	rep.Commit = commit

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	c, err := newConnector(t, verifyFlags.trustHost).dial(ctx)
	if err != nil {
		return fail(failure(err))
	}
	defer c.Close()
	if planFlags.since == "remote" {
		if err := pl.readMarker(c); err != nil {
			return fail(failure(err))
		}
	}

	var blobs *gitdiff.Blobs
	if pl.repo != nil {
		if blobs, err = pl.repo.OpenBlobs(); err != nil {
			return fail(failure(err))
		}
		defer blobs.Close()
	}
	wants, err := verifyWants(pl, args, commit, blobs, &rep)
	if err != nil {
		return fail(err)
	}

	printVerifyHeader(pl, ref, commit, rep.Scope)
	what := "content"
	if verifyFlags.fast {
		what = "sizes only"
	}
	fmt.Fprintf(term.W, "Checking %d %s on the server (%s)…\n", len(wants), plural(len(wants), "file"), what)
	checks, err := deploy.Verify(ctx, c, wants, verifyFlags.fast, nil)
	if err != nil {
		return fail(failure(err))
	}
	rep.Checked = len(checks)
	for _, ch := range checks {
		if ch.Status != deploy.VerifyOK {
			rep.Problems = append(rep.Problems, ch)
		}
	}
	if verifyFlags.extra {
		known := map[string]bool{}
		for _, w := range wants {
			known[w.Remote] = true
		}
		m := pl.mapper
		skip := func(rel string, isDir bool) bool {
			abs := filepath.Join(m.LocalDir, filepath.FromSlash(rel))
			if isDir {
				return m.SkipsDir(abs)
			}
			return m.Excluded(abs, false)
		}
		for _, dir := range extraDirs(pl, args) {
			ex, err := deploy.Extra(c, t.RemoteRoot, dir, known, skip)
			if err != nil {
				return fail(failure(err))
			}
			rep.Extra = append(rep.Extra, ex...)
		}
		rep.ExtraDone = true
	}

	ok := len(rep.Problems) == 0 && len(rep.Extra) == 0
	rep.Result, rep.ExitCode = "match", exitOK
	if !ok {
		rep.Result, rep.ExitCode = "mismatch", exitDrift
	}
	printVerify(rep)
	if jsonW != nil {
		emitJSON(rep)
	}
	if !ok {
		return silentExit(exitDrift)
	}
	return nil
}

// verifyWants lists what the server should have for the chosen scope.
func verifyWants(pl *planned, args []string, commit string, blobs *gitdiff.Blobs, rep *jsonVerify) ([]deploy.Want, error) {
	m := pl.mapper
	ranged := planFlags.since != "" || planFlags.sinceDate != ""
	var items []deploy.Item
	var deletes []deploy.Item
	switch {
	case ranged:
		if err := pl.build(); err != nil {
			return nil, err
		}
		rep.Scope = "range"
		rep.Base = planJSON("verify", pl).Base
		items, deletes = pl.plan.Uploads, pl.plan.Deletes
	case len(args) > 0:
		p, err := m.FromPaths(args)
		if err != nil {
			return nil, usageErr(err)
		}
		rep.Scope = "paths"
		items = p.Uploads
	default:
		tree, err := pl.repo.Tree(commit)
		if err != nil {
			return nil, failure(err)
		}
		for _, tf := range tree {
			abs := filepath.Join(pl.repo.Root, filepath.FromSlash(tf.Path))
			rel, err := filepath.Rel(m.LocalDir, abs)
			if err != nil || strings.HasPrefix(rel, "..") || m.Excluded(abs, false) {
				continue
			}
			rel = filepath.ToSlash(rel)
			items = append(items, deploy.Item{Op: deploy.Upload, Rel: rel, Local: abs, Remote: remote.Join(m.Target.RemoteRoot, rel), Size: tf.Size})
		}
		all, err := m.All()
		if err != nil {
			return nil, usageErr(err)
		}
		for _, it := range all.Uploads {
			if m.Included(it.Local) {
				items = append(items, it)
			}
		}
	}

	var wants []deploy.Want
	for _, it := range items {
		w, err := wantFor(pl, it, commit, blobs)
		if err != nil {
			return nil, failure(err)
		}
		wants = append(wants, w)
	}
	for _, it := range deletes {
		wants = append(wants, deploy.Want{Rel: it.Rel, Remote: it.Remote, Absent: true})
	}
	return wants, nil
}

// wantFor takes the committed file when git tracks it, otherwise the
// working-tree file (include patterns, untracked paths).
func wantFor(pl *planned, it deploy.Item, commit string, blobs *gitdiff.Blobs) (deploy.Want, error) {
	w := deploy.Want{Rel: it.Rel, Remote: it.Remote}
	if blobs != nil && commit != "" && !pl.mapper.Included(it.Local) {
		rel, err := filepath.Rel(pl.repo.Root, it.Local)
		if err == nil {
			data, ok, err := blobs.Get(commit, filepath.ToSlash(rel))
			if err != nil {
				return w, err
			}
			if ok {
				w.Size = int64(len(data))
				w.Content = func() ([]byte, error) { return data, nil }
				return w, nil
			}
		}
	}
	fi, err := os.Stat(it.Local)
	if os.IsNotExist(err) {
		w.Absent = true
		return w, nil
	}
	if err != nil {
		return w, err
	}
	local := it.Local
	w.Size = fi.Size()
	w.Content = func() ([]byte, error) { return os.ReadFile(local) }
	return w, nil
}

// extraDirs are the remote directories --extra walks.
func extraDirs(pl *planned, args []string) []string {
	m := pl.mapper
	if len(args) == 0 {
		return []string{m.Target.RemoteRoot}
	}
	var dirs []string
	for _, a := range args {
		abs, err := filepath.Abs(a)
		if err != nil {
			continue
		}
		if fi, err := os.Stat(abs); err != nil || !fi.IsDir() {
			continue
		}
		rel, err := filepath.Rel(m.LocalDir, abs)
		if err != nil || strings.HasPrefix(rel, "..") {
			continue
		}
		dirs = append(dirs, remote.Join(m.Target.RemoteRoot, filepath.ToSlash(rel)))
	}
	return dirs
}

func printVerifyHeader(pl *planned, ref, commit, scope string) {
	st := term.T.Styles
	t := pl.sess.target
	label := func(s string) string { return st.TextMuted.Render(fmt.Sprintf("%-9s", s)) }
	fmt.Fprintln(term.W, st.AppTitle.Render("hoist verify"))
	fmt.Fprintf(term.W, "%s %s  %s\n", label("target:"), envLabel(t), t.URL())
	fmt.Fprintf(term.W, "%s %s (%s)\n", label("config:"), t.Name, pl.sess.project.Source)
	if commit != "" {
		fmt.Fprintf(term.W, "%s %s, %s\n", label("compare:"), ref, pl.repo.Describe(commit))
	} else {
		fmt.Fprintf(term.W, "%s working tree (not a git repository)\n", label("compare:"))
	}
	if scope == "range" {
		fmt.Fprintf(term.W, "%s %s\n", label("range:"), rangeLabel(pl))
	}
	fmt.Fprintln(term.W)
}

func printVerify(rep jsonVerify) {
	st := term.T.Styles
	groups := []struct{ status, title string }{
		{deploy.VerifyMissing, "MISSING ON THE SERVER"},
		{deploy.VerifyDiffers, "DIFFERENT ON THE SERVER"},
		{deploy.VerifyUnexpected, "DELETED LOCALLY, STILL ON THE SERVER"},
	}
	for _, g := range groups {
		var rows []deploy.Check
		for _, ch := range rep.Problems {
			if ch.Status == g.status {
				rows = append(rows, ch)
			}
		}
		if len(rows) == 0 {
			continue
		}
		fmt.Fprintln(term.W, st.SectionHeader.Render(fmt.Sprintf("%s (%d):", g.title, len(rows))))
		for _, ch := range rows {
			detail := ""
			if g.status == deploy.VerifyDiffers {
				if ch.LocalSize != ch.RemoteSize {
					detail = fmt.Sprintf("  local %s, server %s", format.Size(ch.LocalSize), format.Size(ch.RemoteSize))
				} else {
					detail = "  same size, different content"
				}
			}
			fmt.Fprintf(term.W, "  %s%s\n", ch.Rel, st.TextMuted.Render(detail))
		}
		fmt.Fprintln(term.W)
	}
	if len(rep.Extra) > 0 {
		fmt.Fprintln(term.W, st.SectionHeader.Render(fmt.Sprintf("ONLY ON THE SERVER (%d):", len(rep.Extra))))
		for _, ch := range rep.Extra {
			fmt.Fprintf(term.W, "  %s%s\n", ch.Rel, st.TextMuted.Render("  "+format.Size(ch.RemoteSize)))
		}
		fmt.Fprintln(term.W)
	}
	if rep.Result == "match" {
		msg := fmt.Sprintf("All %d %s match", rep.Checked, plural(rep.Checked, "file"))
		if rep.Fast {
			msg += " by size"
		}
		if rep.ExtraDone {
			msg += ", and the server has no extra files"
		}
		term.Pass(msg + ".")
		return
	}
	term.Fail(fmt.Sprintf("%d of %d %s do not match; %d extra on the server.", len(rep.Problems), rep.Checked, plural(rep.Checked, "file"), len(rep.Extra)))
}
