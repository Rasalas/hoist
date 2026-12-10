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
	"github.com/rasalas/hoist/internal/ui/view"
	"github.com/spf13/cobra"
)

type verifyOptions struct {
	rng       rangeFlags
	ref       string
	extra     bool
	fast      bool
	json      bool
	trustHost bool
}

func newVerifyCmd(c *cli) *cobra.Command {
	o := &verifyOptions{}
	cmd := &cobra.Command{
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
		RunE: func(cmd *cobra.Command, args []string) error { return c.runVerify(cmd, args, o) },
	}
	f := cmd.Flags()
	f.StringVar(&o.rng.since, "since", "", "check only files changed since this ref (\"remote\" for the deploy marker)")
	f.StringVar(&o.rng.sinceDate, "since-date", "", "check only files changed since the last commit before DATE")
	f.StringVar(&o.ref, "ref", "", "commit to compare with (default HEAD)")
	f.BoolVar(&o.extra, "extra", false, "also list files that exist only on the server")
	f.BoolVar(&o.fast, "fast", false, "compare sizes only, without downloading")
	f.BoolVar(&o.json, "json", false, "print the result as JSON")
	f.BoolVar(&o.trustHost, "trust-host-key", false, "accept and save an unknown SFTP host key")
	return cmd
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

func (c *cli) runVerify(cmd *cobra.Command, args []string, o *verifyOptions) error {
	if o.json {
		c.startJSON()
	}
	ranged := o.rng.since != "" || o.rng.sinceDate != ""
	if ranged && o.ref != "" {
		return usagef("--since and --since-date always end at HEAD; --ref does not combine with them")
	}
	if ranged && o.extra {
		return usagef("--extra looks at whole directories; use it without --since")
	}
	pl, err := c.newPlanned(o.rng, args)
	if err != nil {
		return err
	}
	t := pl.sess.target
	rep := jsonVerify{Schema: jsonSchema, Command: "verify", Target: targetJSON(t), Fast: o.fast,
		Problems: []deploy.Check{}, Extra: []deploy.Check{}, Scope: "all"}
	fail := func(err error) error {
		rep.Result, rep.Error = "error", err.Error()
		if c.jsonW != nil {
			rep.ExitCode = exitFailure
			if ee, ok := err.(*exitError); ok {
				rep.ExitCode = ee.code
			}
			c.emitJSON(rep)
		}
		return err
	}

	ref := o.ref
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
		commit = rg.Base // ResolveExact names the ref Base; Head is always HEAD
	} else if len(args) == 0 || o.ref != "" {
		return fail(usagef("not a git repository; pass the paths to verify"))
	}
	rep.Commit = commit

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	scr := c.newScreen("verify", projectMeta(pl.sess))
	defer scr.stop()
	client, conn, err := scr.connect(ctx, t, o.trustHost)
	if err != nil {
		return fail(failure(err))
	}
	defer client.Close()
	scr.stop()
	scr.print(scr.targetCard(pl.sess, connStatus(client, conn)))
	if pl.rf.since == "remote" {
		if err := pl.readMarker(ctx, client); err != nil {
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

	checks, err := deploy.Verify(ctx, client, wants, o.fast, func(done, total int) {
		scr.spin(fmt.Sprintf("Comparing with the server  %d of %d", done, total))
	})
	scr.stop()
	if err != nil {
		return fail(failure(err))
	}
	rep.Checked = len(checks)
	for _, ch := range checks {
		if ch.Status != deploy.VerifyOK {
			rep.Problems = append(rep.Problems, ch)
		}
	}
	if o.extra {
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
		scr.spin("Looking for files only on the server")
		for _, dir := range extraDirs(pl, args) {
			ex, err := deploy.Extra(ctx, client, t.RemoteRoot, dir, known, skip)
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
	scr.stop()
	scr.verifyCard(pl, rep)
	if c.jsonW != nil {
		c.emitJSON(rep)
	}
	if !ok {
		return silentExit(exitDrift)
	}
	return nil
}

// verifyWants lists what the server should have for the chosen scope.
func verifyWants(pl *planned, args []string, commit string, blobs *gitdiff.Blobs, rep *jsonVerify) ([]deploy.Want, error) {
	m := pl.mapper
	ranged := pl.rf.since != "" || pl.rf.sinceDate != ""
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
		abs := pl.sess.cli.absPath(a)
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

// verifyCompare names what the server was compared with.
func verifyCompare(pl *planned, rep jsonVerify) string {
	what := "working tree (not a git repository)"
	if rep.Commit != "" {
		what = rep.Ref + " " + term.T.Glyphs.Sep + " " + pl.repo.Describe(rep.Commit)
	}
	if rep.Scope == "range" {
		what += " " + term.T.Glyphs.Sep + " " + rangeLabel(pl)
	}
	if rep.Fast {
		what += " " + term.T.Glyphs.Sep + " sizes only"
	}
	return what
}

// verifyCard prints the result of a verify.
func (s *screen) verifyCard(pl *planned, rep jsonVerify, more ...view.Part) {
	th := term.T
	var parts []view.Part
	parts = append(parts, view.Muted("compared with "+verifyCompare(pl, rep)))
	shown := 0
	add := func(p view.Part) {
		if shown < 200 {
			parts = append(parts, p)
		}
		shown++
	}
	for _, ch := range rep.Problems {
		switch ch.Status {
		case deploy.VerifyMissing:
			add(view.Bad(th, "missing on the server  "+ch.Rel))
		case deploy.VerifyDiffers:
			detail := "same size, different content"
			if ch.LocalSize != ch.RemoteSize {
				detail = fmt.Sprintf("local %s, server %s", format.Size(ch.LocalSize), format.Size(ch.RemoteSize))
			}
			add(view.Bad(th, "different  "+ch.Rel+"  ("+detail+")"))
		case deploy.VerifyUnexpected:
			add(view.Warn(th, "deleted locally, still on the server  "+ch.Rel))
		}
	}
	for _, ch := range rep.Extra {
		add(view.Warn(th, "only on the server  "+ch.Rel+"  ("+format.Size(ch.RemoteSize)+")"))
	}
	if shown > 200 {
		parts = append(parts, view.Muted(fmt.Sprintf("and %d more (--json lists all)", shown-200)))
	}
	parts = append(parts, more...)
	if rep.Result == "match" {
		msg := fmt.Sprintf("All %d files match", rep.Checked)
		if rep.Checked == 1 {
			msg = "The 1 file matches"
		}
		if rep.Fast {
			msg += " by size"
		}
		if rep.ExtraDone {
			msg += "; no extra files on the server"
		}
		s.message(true, msg, parts...)
		return
	}
	s.message(false, fmt.Sprintf("%d of %d %s do not match %s %d extra on the server", len(rep.Problems), rep.Checked, plural(rep.Checked, "file"), th.Glyphs.Sep, len(rep.Extra)), parts...)
}
