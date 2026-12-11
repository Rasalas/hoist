package app

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/user"
	"path/filepath"
	"strings"
	"time"

	"github.com/rasalas/hoist/internal/config"
	"github.com/rasalas/hoist/internal/deploy"
	"github.com/rasalas/hoist/internal/gitdiff"
	"github.com/rasalas/hoist/internal/meta"
	"github.com/rasalas/hoist/internal/remote"
)

// Range selects what a plan compares: --since, --since-date, -u, --all.
type Range struct {
	Since       string
	SinceDate   string
	Uncommitted bool
	All         bool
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
	rf Range
	// noIncludes and fast are push's --no-includes and --fast.
	noIncludes, fast bool
	app              *App
	sess             *Session
	mapper           *deploy.Mapper
	repo             *gitdiff.Repo // nil outside a git repository (explicit paths only)
	plan             deploy.Plan
	paths            []string
	mode             string
	rng              *gitdiff.Range // nil for explicit paths and --all

	marker     *meta.Marker
	markerRaw  []byte
	markerRead bool // the server was asked for its marker
	// state is the server's .hoist/ folder as read with the marker.
	state meta.State
	// live is the release current points at (release targets, once read).
	live *deploy.ReleaseState
	// docroot describes the docroot of a release target for status.
	docroot []Note

	dirty        []string // uncommitted paths that are not part of the plan
	dirtyPlanned int      // planned uploads whose working-tree copy differs from HEAD

	// includes are include-pattern files that join a range push and
	// includeDeletes recorded ones that are gone locally (ADR 029).
	includes       []deploy.Item
	includeDeletes []deploy.Item
	incl           IncludeCheck

	// overlay are the uploads and deletes a push adds for paths the marker
	// records as uploaded uncommitted (ADR 036); fromCommit marks uploads of
	// the committed version, copied to committedDir when the working tree differs.
	overlay      []deploy.Item
	fromCommit   map[string]bool
	committedDir string
	overlayGone  []string // recorded paths no longer on the server
	// dirtyUploads are the candidate uploads whose content is in no commit.
	dirtyUploads deploy.Overlay
	// pulled is the target's pulled record (ADR 045).
	pulled map[string]PulledFile
}

func (a *App) newPlanned(rf Range, paths []string) (*planned, error) {
	if rf.Since != "" && rf.SinceDate != "" {
		return nil, Usagef("use either --since or --since-date")
	}
	if rf.All && (rf.Since != "" || rf.SinceDate != "" || rf.Uncommitted || len(paths) > 0) {
		return nil, Usagef("--all uploads everything below the local root; it does not combine with --since, --since-date, -u or paths")
	}
	s, err := a.LoadSession()
	if err != nil {
		return nil, err
	}
	return a.plannedFor(s, rf, paths)
}

func (a *App) plannedFor(s *Session, rf Range, paths []string) (*planned, error) {
	m, err := deploy.NewMapper(s.Project.Root, s.Target)
	if err != nil {
		return nil, Usage(err)
	}
	pl := &planned{rf: rf, app: a, sess: s, mapper: m, paths: paths}
	if repo, err := gitdiff.Open(s.Project.Root); err == nil {
		pl.repo = repo
	}
	return pl, nil
}

// localPaths are the path arguments resolved against the working directory.
func (pl *planned) localPaths() []string {
	var out []string
	for _, p := range pl.paths {
		out = append(out, pl.app.AbsPath(p))
	}
	return out
}

// pathsOnly is true when explicit paths are uploaded as they are.
func (pl *planned) pathsOnly() bool {
	return len(pl.paths) > 0 && pl.rf.Since == "" && pl.rf.SinceDate == "" && !pl.rf.Uncommitted
}

// wantsMarker reports whether the base depends on the server's marker.
func (pl *planned) wantsMarker() bool {
	if pl.rf.Since == "remote" {
		return true
	}
	return pl.rf.Since == "" && pl.rf.SinceDate == "" && !pl.pathsOnly() && !pl.rf.All
}

// readMarker reads the server's .hoist/ folder: the deploy marker and the include manifest.
func (pl *planned) readMarker(ctx context.Context, c remote.Client) error {
	st, err := meta.Store{C: c, Root: pl.sess.Target.MetaRoot()}.ReadState(ctx)
	if err != nil {
		return err
	}
	if st.MarkerErr != nil {
		return st.MarkerErr
	}
	pl.state = st
	pl.marker, pl.markerRaw, pl.markerRead = st.Marker, st.MarkerRaw, true
	return nil
}

// build resolves the base and computes the plan.
func (pl *planned) build() error {
	m := pl.mapper
	switch {
	case pl.rf.All:
		p, err := m.All()
		if err != nil {
			return Usage(err)
		}
		for i, it := range p.Uploads {
			p.Uploads[i].Include = m.Included(it.Local)
		}
		pl.plan, pl.mode = p, modeAll
		pl.skipLinkStubs()
		pl.countDirty()
		return nil
	case pl.pathsOnly():
		p, err := m.FromPaths(pl.localPaths())
		if err != nil {
			return Usage(err)
		}
		pl.plan, pl.mode = p, modePaths
		pl.skipLinkStubs()
		pl.countDirty()
		return nil
	}
	if pl.repo == nil {
		return Usagef("not a git repository; pass the paths to upload")
	}
	repo := pl.repo
	var (
		rng gitdiff.Range
		err error
	)
	switch {
	case pl.rf.Since == "remote":
		if !pl.markerRead {
			return Usagef("--since remote needs to read the server's deploy marker; it does not work offline")
		}
		if pl.marker == nil {
			return Usagef("no deploy marker (.hoist/deployed.json) on %s.\nFor the first deploy pass --since REF or --since-date DATE; hoist writes the marker after a complete push", pl.sess.Target.Name)
		}
		rng, err = pl.markerRange()
		pl.mode = modeMarker
	case pl.rf.Since != "":
		rng, err = repo.Resolve(pl.rf.Since)
		pl.mode = modeRef
	case pl.rf.SinceDate != "":
		var sha string
		if sha, err = repo.CommitBefore(pl.rf.SinceDate); err == nil {
			rng, err = repo.ResolveExact(sha, "before "+pl.rf.SinceDate)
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
		return Usage(err)
	}
	changes, err := repo.Changes(rng, pl.rf.Uncommitted)
	if err != nil {
		return Usage(err)
	}
	pl.rng = &rng
	pl.plan = m.FromChanges(repo.Root, changes)
	if len(pl.paths) > 0 {
		if pl.plan, err = m.Restrict(pl.plan, pl.localPaths()); err != nil {
			return Usage(err)
		}
	}
	pl.skipLinkStubs()
	pl.countDirty()
	return nil
}

// skipLinkStubs skips files git tracks as symlinks: without symlink support
// (Git for Windows' default) the checkout holds a plain file with the target
// path, which must not reach the server in place of the link.
func (pl *planned) skipLinkStubs() {
	if pl.repo == nil || len(pl.plan.Uploads) == 0 {
		return
	}
	modes, err := pl.repo.Modes()
	if err != nil {
		return
	}
	keep := pl.plan.Uploads[:0]
	for _, it := range pl.plan.Uploads {
		rel, err := filepath.Rel(pl.repo.Root, it.Local)
		if err == nil && modes[filepath.ToSlash(rel)] == gitdiff.ModeSymlink {
			pl.plan.Skipped = append(pl.plan.Skipped, deploy.Skip{Path: filepath.ToSlash(rel), Reason: "symbolic link"})
			continue
		}
		keep = append(keep, it)
	}
	pl.plan.Uploads = keep
}

// empty reports whether there is nothing to upload or delete, include files counted.
func (pl *planned) empty() bool {
	return pl.plan.Empty() && len(pl.includes) == 0 && len(pl.includeDeletes) == 0 && len(pl.overlay) == 0
}

// Include check modes, as shown in JSON.
const (
	includesOff      = "off"      // --no-includes
	includesManifest = "manifest" // compared with the server's include manifest
	includesCompare  = "compare"  // no manifest yet: compared with the server's files
)

// IncludeCheck says how a range push compared include files with the server.
type IncludeCheck struct {
	Mode      string // "" when the push has no include files to check
	Unchanged int    // match the manifest
	Listed    int    // folders listed
	Tampered  []string
	Damaged   string // why the manifest was not used
}

// checkIncludes compares include files with the server on range pushes,
// which git alone would leave out, and on --all (ADR 029). With the server's include
// manifest the comparison is local: unchanged folders are skipped, changed
// files join the run, and recorded files gone locally become delete
// candidates. Without one, every include file is compared with the server
// once (sizes, then content unless fast) and the run records the manifest.
func (pl *planned) checkIncludes(ctx context.Context, c remote.Client) error {
	pl.includes, pl.includeDeletes, pl.incl = nil, nil, IncludeCheck{}
	all := pl.mode == modeAll
	if (pl.rng == nil && !all) || len(pl.sess.Target.Include) == 0 {
		return nil
	}
	if pl.noIncludes {
		pl.incl.Mode = includesOff
		return nil
	}
	var files []deploy.Item
	if all {
		// --all takes its include files out of the plan; the check below puts back what the server needs.
		var rest []deploy.Item
		for _, it := range pl.plan.Uploads {
			if it.Include {
				files = append(files, it)
			} else {
				rest = append(rest, it)
			}
		}
		pl.plan.Uploads = rest
	} else {
		var err error
		if files, err = pl.mapper.Includes(pl.localPaths()); err != nil {
			return err
		}
	}
	inPlan := map[string]bool{}
	for _, it := range append(append([]deploy.Item{}, pl.plan.Uploads...), pl.plan.Deletes...) {
		inPlan[it.Rel] = true
	}
	man := pl.state.Includes
	if pl.state.IncludesErr != nil {
		pl.incl.Damaged = pl.state.IncludesErr.Error()
	}
	if man == nil {
		pl.incl.Mode = includesCompare
		return pl.compareIncludes(ctx, c, files, inPlan)
	}
	pl.incl.Mode = includesManifest
	cache := meta.OpenHashCache(filepath.Join(pl.sess.Project.Root, config.CacheDir))
	var local []deploy.LocalInclude
	for _, it := range files {
		key, err := filepath.Rel(pl.sess.Project.Root, it.Local)
		if err != nil {
			key = it.Local
		}
		size, sum, err := cache.Sum(filepath.ToSlash(key), it.Local)
		if err != nil {
			return fmt.Errorf("hash %s: %w", it.Rel, err)
		}
		it.Size = size
		local = append(local, deploy.LocalInclude{Item: it, Sum: sum})
	}
	if err := cache.Save(); err != nil {
		pl.app.emit(Warn{Text: "could not save the hash cache: " + err.Error()})
	}
	scoped, err := pl.scopedIncludes(man)
	if err != nil {
		return err
	}
	gone := func(rel string) bool {
		_, err := os.Lstat(filepath.Join(pl.mapper.LocalDir, filepath.FromSlash(rel)))
		return errors.Is(err, fs.ErrNotExist)
	}
	chk, err := deploy.CompareIncludes(ctx, c, pl.sess.Target.LiveRoot(), local, scoped, gone)
	if err != nil {
		return fmt.Errorf("compare include files: %w", err)
	}
	pl.incl.Unchanged, pl.incl.Listed, pl.incl.Tampered = chk.Unchanged, chk.Listed, chk.Tampered
	for _, it := range chk.Uploads {
		if !inPlan[it.Rel] {
			pl.includes = append(pl.includes, it)
		}
	}
	for _, it := range chk.Deletes {
		if !inPlan[it.Rel] {
			pl.includeDeletes = append(pl.includeDeletes, it)
		}
	}
	return nil
}

// scopedIncludes limits the manifest to the push's path arguments.
func (pl *planned) scopedIncludes(man *meta.Includes) (*meta.Includes, error) {
	if len(pl.paths) == 0 {
		return man, nil
	}
	var items []deploy.Item
	for rel := range man.Files {
		items = append(items, deploy.Item{Rel: rel})
	}
	kept, err := pl.mapper.Restrict(deploy.Plan{Uploads: items}, pl.localPaths())
	if err != nil {
		return nil, err
	}
	out := meta.NewIncludes()
	for _, it := range kept.Uploads {
		out.Files[it.Rel] = man.Files[it.Rel]
	}
	return out, nil
}

// compareIncludes is the check without a manifest: one listing per folder
// gives the sizes; missing and changed files join the run, and files of
// equal size join too unless fast, so the inspection compares their content.
func (pl *planned) compareIncludes(ctx context.Context, c remote.Client, files []deploy.Item, inPlan map[string]bool) error {
	var cand []deploy.Item
	var wants []deploy.Want
	for _, it := range files {
		if !inPlan[it.Rel] {
			cand = append(cand, it)
			wants = append(wants, deploy.Want{Rel: it.Rel, Remote: it.Remote, Size: it.Size})
		}
	}
	checks, err := deploy.Verify(ctx, c, wants, deploy.VerifyOptions{Fast: true})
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
			if pl.fast {
				continue
			}
		}
		pl.includes = append(pl.includes, it)
	}
	return nil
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
		case !pl.rf.Uncommitted && pl.mode != modeAll && pl.mode != modePaths:
			pl.dirty = append(pl.dirty, d)
		}
	}
}

func (pl *planned) markerRange() (gitdiff.Range, error) {
	mk := pl.marker
	if !pl.repo.HasCommit(mk.Commit) {
		return gitdiff.Range{}, fmt.Errorf("the server's deploy marker names commit %s (%s), which is not in this repository.\n"+
			"Fetch the full history (CI: fetch-depth: 0 / GIT_DEPTH: 0) or pass --since REF or --since-date DATE",
			gitdiff.Short(mk.Commit), MarkerSummary(mk))
	}
	return pl.repo.ResolveExact(mk.Commit, "deployed "+gitdiff.Short(mk.Commit))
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
	base, note := pl.commitBase(blobs)
	// Paths uploaded uncommitted are expected as hoist uploaded them (ADR 036).
	rec := pl.marker.OverlayEntries()
	return func(it deploy.Item) (deploy.Expect, error) {
		if e, ok := rec[it.Rel]; ok {
			return pl.overlayExpect(it, e), nil
		}
		return base(it)
	}, note
}

func (pl *planned) commitBase(blobs *gitdiff.Blobs) (deploy.BaseFunc, string) {
	commit := pl.baseCommit()
	if commit == "" || blobs == nil {
		return func(it deploy.Item) (deploy.Expect, error) { return pl.includeExpect(it), nil },
			"no base commit known, so changes made on the server are not detected (pass --since, or deploy once to create a marker)"
	}
	m, root := pl.mapper, pl.repo.Root
	return func(it deploy.Item) (deploy.Expect, error) {
		abs := filepath.Join(m.LocalDir, filepath.FromSlash(it.Rel))
		if it.Include || m.Included(abs) {
			return pl.includeExpect(it), nil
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

// overlayExpect is the recorded upload, with its content while the working
// tree still holds it.
func (pl *planned) overlayExpect(it deploy.Item, e meta.OverlayFile) deploy.Expect {
	x := deploy.ExpectOverlay(e)
	if !x.Known {
		return x
	}
	data, err := os.ReadFile(filepath.Join(pl.mapper.LocalDir, filepath.FromSlash(it.Rel)))
	if err == nil && deploy.SumBytes(data) == e.SHA256 {
		x.Content = data
	}
	return x
}

// includeExpect is what the include manifest recorded for an include file;
// files it does not record are not drift-checked.
func (pl *planned) includeExpect(it deploy.Item) deploy.Expect {
	if !it.Include {
		return deploy.Expect{}
	}
	if e, ok := pl.state.Includes.Lookup(it.Rel); ok {
		return deploy.ExpectRecorded(e)
	}
	return deploy.Expect{}
}

// newMarker describes HEAD plus the overlay as deployed. ok is false when there is no commit.
func (pl *planned) newMarker(backupID string, overlay deploy.Overlay) ([]byte, bool) {
	if pl.repo == nil {
		return nil, false
	}
	head := pl.head()
	if head == "" {
		return nil, false
	}
	m := &meta.Marker{
		Schema: meta.MarkerSchema, Commit: head, Branch: pl.repo.Branch(pl.app.RT.Getenv), DeployedAt: pl.app.RT.now().UTC().Truncate(time.Second),
		User: pl.app.localUser(), HoistVersion: pl.app.RT.Version, Target: pl.sess.Target.Name, Backup: backupID,
	}
	m.SetOverlay(overlay)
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
	return uploads == fromGit(pl.plan.Uploads)
}

// localUser prefers the CI's actor over the runner's OS account.
func (a *App) localUser() string {
	if a.RT.User != "" {
		return a.RT.User
	}
	for _, k := range []string{"GITHUB_ACTOR", "GITLAB_USER_LOGIN"} {
		if v := a.RT.Getenv(k); v != "" {
			return v
		}
	}
	if u, err := user.Current(); err == nil && u.Username != "" {
		return u.Username
	}
	return a.RT.Getenv("USER")
}
