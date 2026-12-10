package cmd

import (
	"context"
	"fmt"
	"os"
	"os/user"
	"path/filepath"
	"strings"
	"time"

	"github.com/rasalas/hoist/internal/deploy"
	"github.com/rasalas/hoist/internal/gitdiff"
	"github.com/rasalas/hoist/internal/meta"
	"github.com/rasalas/hoist/internal/remote"
	"github.com/spf13/cobra"
)

// rangeFlags select what a plan compares: --since, --since-date, -u, --all.
type rangeFlags struct {
	since       string
	sinceDate   string
	uncommitted bool
	all         bool
}

func addPlanFlags(c *cobra.Command, rf *rangeFlags) {
	f := c.Flags()
	f.StringVar(&rf.since, "since", "", "git ref to compare HEAD with, or \"remote\" for the commit in the server's deploy marker")
	f.StringVar(&rf.sinceDate, "since-date", "", "compare with the last commit on this branch before DATE (e.g. 2026-11-01 or \"2 weeks ago\")")
	f.BoolVarP(&rf.uncommitted, "uncommitted", "u", false, "include staged, unstaged and untracked files")
	f.BoolVar(&rf.all, "all", false, "every deployable file below the local root, not just changes")
}

// Base modes, as shown to the user and in JSON.
const (
	modeMarker    = "marker"
	modeRef       = "ref"
	modeDate      = "date"
	modeMergeBase = "merge-base"
	modePaths     = "paths"
	modeAll       = "all"
)

// planned is a plan plus the context needed to describe, check and run it.
type planned struct {
	rf rangeFlags
	// withIncludes and fast are push's --with-includes and --fast.
	withIncludes, fast bool
	sess               *session
	mapper             *deploy.Mapper
	repo               *gitdiff.Repo // nil outside a git repository (explicit paths only)
	plan               deploy.Plan
	paths              []string
	mode               string
	rng                *gitdiff.Range // nil for explicit paths and --all

	marker     *meta.Marker
	markerRaw  []byte
	markerRead bool // the server was asked for its marker

	dirty        []string // uncommitted paths that are not part of the plan
	dirtyPlanned int      // planned uploads whose working-tree copy differs from HEAD

	// includes are include-pattern files that join a range push; includeChanges
	// counts those that differ from the server by size.
	includes       []deploy.Item
	includeChanges int
}

func (c *cli) newPlanned(rf rangeFlags, paths []string) (*planned, error) {
	if rf.since != "" && rf.sinceDate != "" {
		return nil, usagef("use either --since or --since-date")
	}
	if rf.all && (rf.since != "" || rf.sinceDate != "" || rf.uncommitted || len(paths) > 0) {
		return nil, usagef("--all uploads everything below the local root; it does not combine with --since, --since-date, -u or paths")
	}
	s, err := c.loadSession()
	if err != nil {
		return nil, err
	}
	m, err := deploy.NewMapper(s.project.Root, s.target)
	if err != nil {
		return nil, usageErr(err)
	}
	pl := &planned{rf: rf, sess: s, mapper: m, paths: paths}
	if repo, err := gitdiff.Open(s.project.Root); err == nil {
		pl.repo = repo
	}
	return pl, nil
}

// localPaths are the path arguments resolved against the working directory.
func (pl *planned) localPaths() []string {
	var out []string
	for _, p := range pl.paths {
		out = append(out, pl.sess.cli.absPath(p))
	}
	return out
}

// pathsOnly is true when explicit paths are uploaded as they are.
func (pl *planned) pathsOnly() bool {
	return len(pl.paths) > 0 && pl.rf.since == "" && pl.rf.sinceDate == "" && !pl.rf.uncommitted
}

// wantsMarker reports whether the base depends on the server's marker.
func (pl *planned) wantsMarker() bool {
	if pl.rf.since == "remote" {
		return true
	}
	return pl.rf.since == "" && pl.rf.sinceDate == "" && !pl.pathsOnly() && !pl.rf.all
}

// readMarker fetches .hoist/deployed.json from the server.
func (pl *planned) readMarker(ctx context.Context, c remote.Client) error {
	m, raw, err := meta.Store{C: c, Root: pl.sess.target.RemoteRoot}.ReadMarker(ctx)
	if err != nil {
		return err
	}
	pl.marker, pl.markerRaw, pl.markerRead = m, raw, true
	return nil
}

// build resolves the base and computes the plan.
func (pl *planned) build() error {
	m := pl.mapper
	switch {
	case pl.rf.all:
		p, err := m.All()
		if err != nil {
			return usageErr(err)
		}
		pl.plan, pl.mode = p, modeAll
		pl.countDirty()
		return nil
	case pl.pathsOnly():
		p, err := m.FromPaths(pl.localPaths())
		if err != nil {
			return usageErr(err)
		}
		pl.plan, pl.mode = p, modePaths
		pl.countDirty()
		return nil
	}
	if pl.repo == nil {
		return usagef("not a git repository; pass the paths to upload")
	}
	repo := pl.repo
	var (
		rng gitdiff.Range
		err error
	)
	switch {
	case pl.rf.since == "remote":
		if !pl.markerRead {
			return usagef("--since remote needs to read the server's deploy marker; it does not work offline")
		}
		if pl.marker == nil {
			return usagef("no deploy marker (.hoist/deployed.json) on %s.\nFor the first deploy pass --since REF or --since-date DATE; hoist writes the marker after a complete push", pl.sess.target.Name)
		}
		rng, err = pl.markerRange()
		pl.mode = modeMarker
	case pl.rf.since != "":
		rng, err = repo.Resolve(pl.rf.since)
		pl.mode = modeRef
	case pl.rf.sinceDate != "":
		var sha string
		if sha, err = repo.CommitBefore(pl.rf.sinceDate); err == nil {
			rng, err = repo.ResolveExact(sha, "before "+pl.rf.sinceDate)
		}
		pl.mode = modeDate
	case pl.marker != nil:
		rng, err = pl.markerRange()
		pl.mode = modeMarker
	default:
		rng, err = repo.Resolve("")
		pl.mode = modeMergeBase
	}
	if err != nil {
		return usageErr(err)
	}
	changes, err := repo.Changes(rng, pl.rf.uncommitted)
	if err != nil {
		return usageErr(err)
	}
	pl.rng = &rng
	pl.plan = m.FromChanges(repo.Root, changes)
	if len(pl.paths) > 0 {
		if pl.plan, err = m.Restrict(pl.plan, pl.localPaths()); err != nil {
			return usageErr(err)
		}
	}
	pl.countDirty()
	return nil
}

// empty reports whether there is nothing to upload or delete, include files counted.
func (pl *planned) empty() bool { return pl.plan.Empty() && len(pl.includes) == 0 }

// checkIncludes compares include files with the server on range pushes, which
// otherwise leave them out. With upload set, missing and changed files join
// the run; files of equal size join too unless fast, and the inspection drops
// those the server already has. Without upload only the count is kept, for a hint.
func (pl *planned) checkIncludes(ctx context.Context, c remote.Client, upload, fast bool) error {
	pl.includes, pl.includeChanges = nil, 0
	if pl.rng == nil || len(pl.sess.target.Include) == 0 {
		return nil
	}
	files, err := pl.mapper.Includes(pl.localPaths())
	if err != nil {
		return err
	}
	inPlan := map[string]bool{}
	for _, it := range append(append([]deploy.Item{}, pl.plan.Uploads...), pl.plan.Deletes...) {
		inPlan[it.Rel] = true
	}
	var cand []deploy.Item
	var wants []deploy.Want
	for _, it := range files {
		if !inPlan[it.Rel] {
			cand = append(cand, it)
			wants = append(wants, deploy.Want{Rel: it.Rel, Remote: it.Remote, Size: it.Size})
		}
	}
	checks, err := deploy.Verify(ctx, c, wants, true, nil)
	if err != nil {
		return fmt.Errorf("compare include files: %w", err)
	}
	for i, ch := range checks {
		it := cand[i]
		it.Kind = gitdiff.Modified
		switch ch.Status {
		case deploy.VerifyMissing:
			it.Kind = gitdiff.Added
		case deploy.VerifyOK:
			if upload && !fast {
				pl.includes = append(pl.includes, it)
			}
			continue
		}
		pl.includeChanges++
		if upload {
			pl.includes = append(pl.includes, it)
		}
	}
	return nil
}

// includeHint suggests --with-includes when include files differ by size.
func includeHint(pl *planned) string {
	n := pl.includeChanges
	return fmt.Sprintf("%d include %s (%s) %s from the server by size; push --with-includes uploads them",
		n, plural(n, "file"), strings.Join(pl.sess.target.Include, ", "), plural(n, "differs", "differ"))
}

// countDirty sorts uncommitted files into planned ones and deployable ones
// the plan leaves out. Files hoist never deploys (.hoist/, ignored) are skipped.
func (pl *planned) countDirty() {
	if pl.repo == nil {
		return
	}
	dirty, err := pl.repo.Dirty()
	if err != nil {
		return
	}
	m := pl.mapper
	inPlan := map[string]bool{}
	for _, it := range pl.plan.Uploads {
		inPlan[filepath.Join(m.LocalDir, filepath.FromSlash(it.Rel))] = true
	}
	for _, d := range dirty {
		abs := filepath.Join(pl.repo.Root, filepath.FromSlash(d))
		rel, err := filepath.Rel(m.LocalDir, abs)
		switch {
		case inPlan[abs]:
			pl.dirtyPlanned++
		case err != nil || strings.HasPrefix(rel, ".."), m.Excluded(abs, false):
		case !pl.rf.uncommitted && pl.mode != modeAll && pl.mode != modePaths:
			pl.dirty = append(pl.dirty, d)
		}
	}
}

func (pl *planned) markerRange() (gitdiff.Range, error) {
	mk := pl.marker
	if !pl.repo.HasCommit(mk.Commit) {
		return gitdiff.Range{}, fmt.Errorf("the server's deploy marker names commit %s (%s), which is not in this repository.\n"+
			"Fetch the full history (CI: fetch-depth: 0 / GIT_DEPTH: 0) or pass --since REF or --since-date DATE",
			gitdiff.Short(mk.Commit), markerSummary(mk))
	}
	return pl.repo.ResolveExact(mk.Commit, "deployed "+gitdiff.Short(mk.Commit))
}

// markerSummary is "2026-12-01 09:00 UTC by tbuck from main".
func markerSummary(m *meta.Marker) string {
	s := m.DeployedAt.UTC().Format("2006-01-02 15:04 UTC")
	if m.User != "" {
		s += " by " + m.User
	}
	if m.Branch != "" {
		s += " from " + m.Branch
	}
	if m.Uncommitted {
		s += ", with uncommitted edits"
	}
	switch m.Mark {
	case "verified":
		s += ", marked after a verify"
	case "forced":
		s += ", marked with --force (files did not match)"
	}
	return s
}

// baseCommit is the commit whose content the server should have before the run.
func (pl *planned) baseCommit() string {
	if pl.rng != nil {
		return pl.rng.Base
	}
	if pl.marker != nil && pl.repo != nil && pl.repo.HasCommit(pl.marker.Commit) {
		return pl.marker.Commit
	}
	return ""
}

// baseFunc returns the drift check's expectation per item, reading files at
// the base commit. Files deployed via include patterns have no history, so
// they are not checked. The note explains a missing base.
func (pl *planned) baseFunc(blobs *gitdiff.Blobs) (deploy.BaseFunc, string) {
	commit := pl.baseCommit()
	if commit == "" || blobs == nil {
		return func(deploy.Item) (deploy.Expect, error) { return deploy.Expect{}, nil },
			"no base commit known, so changes made on the server are not detected (pass --since, or deploy once to create a marker)"
	}
	m, root := pl.mapper, pl.repo.Root
	return func(it deploy.Item) (deploy.Expect, error) {
		abs := filepath.Join(m.LocalDir, filepath.FromSlash(it.Rel))
		if m.Included(abs) {
			return deploy.Expect{}, nil
		}
		rel, err := filepath.Rel(root, abs)
		if err != nil {
			return deploy.Expect{}, nil
		}
		data, ok, err := blobs.Get(commit, filepath.ToSlash(rel))
		if err != nil {
			return deploy.Expect{}, err
		}
		if !ok {
			return deploy.ExpectAbsent(), nil
		}
		return deploy.ExpectContent(data), nil
	}, ""
}

// newMarker describes HEAD as deployed. ok is false when there is no commit.
func (pl *planned) newMarker(backupID string) ([]byte, bool) {
	if pl.repo == nil {
		return nil, false
	}
	head := pl.head()
	if head == "" {
		return nil, false
	}
	dirty := pl.rf.uncommitted || pl.dirtyPlanned > 0
	m := &meta.Marker{
		Schema: meta.MarkerSchema, Commit: head, Branch: pl.repo.Branch(), DeployedAt: time.Now().UTC().Truncate(time.Second),
		User: localUser(), HoistVersion: Version, Target: pl.sess.target.Name, Uncommitted: dirty, Backup: backupID,
	}
	return m.Encode(), true
}

// head is the commit the range ends at, or HEAD.
func (pl *planned) head() string {
	if pl.rng != nil {
		return pl.rng.Head
	}
	if pl.repo == nil {
		return ""
	}
	if rg, err := pl.repo.ResolveExact("HEAD", "HEAD"); err == nil {
		return rg.Head
	}
	return ""
}

// complete reports whether running these uploads deploys the whole range, so
// the marker may claim HEAD. Explicit paths and deselected files do not.
func (pl *planned) complete(uploads int) bool {
	if pl.mode == modePaths || (len(pl.paths) > 0 && pl.mode != modeAll) {
		return false
	}
	return uploads == len(pl.plan.Uploads)
}

// localUser prefers the CI's actor over the runner's OS account.
func localUser() string {
	for _, k := range []string{"GITHUB_ACTOR", "GITLAB_USER_LOGIN"} {
		if v := os.Getenv(k); v != "" {
			return v
		}
	}
	if u, err := user.Current(); err == nil && u.Username != "" {
		return u.Username
	}
	return os.Getenv("USER")
}
