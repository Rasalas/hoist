package app

import (
	"context"
	"fmt"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/rasalas/hoist/internal/deploy"
	"github.com/rasalas/hoist/internal/remote"
	"github.com/rasalas/hoist/internal/ui/format"
)

// Ignored copies (ADR 055): files from git that the target's ignore patterns
// keep back now, but that an earlier push left on the server. verify --extra
// lists them, clean --ignored removes them.

// ignoredFiles are the candidates git gives for a target.
type ignoredFiles struct {
	items    []deploy.Item
	deployed []string // what hoist deploys or did at the last push, to tell apart names that differ only in case
	// versions are the blobs each candidate had in git, by Rel, the current or newest first.
	versions map[string][]string
}

// ignoredFiles lists the paths the target's ignore patterns exclude and git
// tracks at HEAD, and those git had before, marked Gone: paths of HEAD's or
// the deployed commit's history that HEAD, the ignore file and the working
// tree no longer have. inScope limits them; nil takes all.
func (pl *planned) ignoredFiles(inScope func(rel string) bool) (*ignoredFiles, error) {
	out := &ignoredFiles{versions: map[string][]string{}}
	head := ""
	if pl.repo != nil {
		head = pl.head()
	}
	if len(pl.sess.Target.Ignore) == 0 || head == "" {
		return out, nil
	}
	entries, err := pl.repo.Entries(head)
	if err != nil {
		return nil, err
	}
	m, root := pl.mapper, pl.repo.Root
	abs := func(p string) string { return filepath.Join(root, filepath.FromSlash(p)) }
	candidate := func(p string) (deploy.Item, bool) {
		it, ok := m.IgnoredItem(abs(p))
		if !ok || inScope != nil && !inScope(it.Rel) || pl.sess.Target.IsReleases() && inShared(pl.sess.Target.Shared, it.Rel) {
			return deploy.Item{}, false
		}
		return it, true
	}
	deployed := map[string]bool{}
	found := map[string]deploy.Item{} // by path in the repository
	for p, e := range entries {
		if it, ok := m.PathItem(abs(p)); ok {
			deployed[it.Rel] = true
		} else if it, ok := candidate(p); ok && e.Regular() {
			found[p] = it
			out.versions[it.Rel] = []string{e.ID}
		}
	}
	revs := []string{head}
	if mk := pl.marker; mk != nil && mk.Commit != head && pl.repo.HasCommit(mk.Commit) {
		revs = append(revs, mk.Commit)
		tree, err := pl.repo.Tree(mk.Commit)
		if err != nil {
			return nil, err
		}
		for _, f := range tree {
			if it, ok := m.PathItem(abs(f.Path)); ok {
				deployed[it.Rel] = true
			}
		}
	}
	keep := func(p string) bool {
		if _, ok := found[p]; ok {
			return true
		}
		if _, tracked := entries[p]; tracked {
			return false
		}
		it, ok := candidate(p)
		if !ok || m.FileIgnores(abs(p)) {
			return false
		}
		if _, err := os.Lstat(abs(p)); err == nil {
			return false // untracked now: somebody keeps it
		}
		it.Gone = true
		found[p] = it
		return true
	}
	dir, err := filepath.Rel(root, m.LocalDir)
	if err != nil || strings.HasPrefix(dir, "..") {
		dir = ""
	}
	versions, err := pl.repo.Versions(revs, filepath.ToSlash(dir), keep)
	if err != nil {
		return nil, err
	}
	for p, it := range found {
		for _, id := range versions[p] {
			if !slices.Contains(out.versions[it.Rel], id) {
				out.versions[it.Rel] = append(out.versions[it.Rel], id)
			}
		}
		if len(out.versions[it.Rel]) > 0 { // a path that only ever was a symlink has none
			out.items = append(out.items, it)
		}
	}
	for rel := range pl.marker.OverlayEntries() {
		deployed[rel] = true
	}
	if inc := pl.state.Includes; inc != nil {
		for rel := range inc.Files {
			deployed[rel] = true
		}
	}
	out.deployed = slices.Sorted(maps.Keys(deployed))
	return out, nil
}

// find looks for the candidates below root on the server.
func (f *ignoredFiles) find(ctx context.Context, c remote.Client, pl *planned, root string) (deploy.IgnoredCopies, error) {
	m := pl.mapper
	return deploy.FindIgnored(ctx, c, deploy.IgnoredSearch{Root: root, Candidates: f.items, Deployed: f.deployed,
		Matches: func(rel string) bool { return m.TargetIgnores(filepath.Join(m.LocalDir, filepath.FromSlash(rel))) }})
}

// verifyIgnored lists the ignored copies for verify --extra, by name and
// size only: whether one was edited matters when it is removed.
func (a *App) verifyIgnored(ctx context.Context, c remote.Client, pl *planned, args []string, rep *VerifyReport) error {
	var scope []string
	for _, arg := range args {
		rel, err := filepath.Rel(pl.mapper.LocalDir, pl.app.AbsPath(arg))
		if err != nil || strings.HasPrefix(rel, "..") {
			continue
		}
		scope = append(scope, filepath.ToSlash(rel))
	}
	if len(args) > 0 && len(scope) == 0 {
		return nil
	}
	inScope, _, err := cleanScope(scope)
	if err != nil {
		return err
	}
	files, err := pl.ignoredFiles(inScope)
	if err != nil {
		return err
	}
	copies, err := files.find(ctx, c, pl, pl.sess.Target.LiveRoot())
	for _, it := range copies.Found {
		rep.Ignored = append(rep.Ignored, deploy.Check{Rel: it.Rel, Remote: it.Remote, Status: deploy.VerifyIgnored, RemoteSize: it.Size, Gone: it.Gone})
	}
	return err
}

func ignoredCount(n int) string {
	return fmt.Sprintf("%d ignored %s from git still there", n, plural(n, "file"))
}

// maxIgnoredRows keeps the list of verify short; clean --ignored shows them all.
const maxIgnoredRows = 10

// ignoredNotes list the ignored copies verify --extra found. They are no
// mismatch: ignoring a file also protects the server's own version.
func ignoredNotes(rep *VerifyReport) []Note {
	var notes []Note
	for i, ch := range rep.Ignored {
		if i == maxIgnoredRows {
			notes = append(notes, warnNote(fmt.Sprintf("and %d more ignored files (--json lists all)", len(rep.Ignored)-i)))
			break
		}
		detail := format.Size(ch.RemoteSize)
		if ch.Gone {
			detail += ", no longer in git"
		}
		notes = append(notes, warnNote("ignored, still on the server  "+ch.Rel+"  ("+detail+")"))
	}
	switch {
	case len(notes) == 0:
	case rep.Target.IsReleases():
		notes = append(notes, muted("the next hoist push builds a release without them"))
	default:
		notes = append(notes, muted("ignored files are no mismatch; hoist clean --ignored removes them, with a backup"))
	}
	return notes
}

// cleanScope turns path arguments, relative to the live root, into a filter.
func cleanScope(args []string) (func(rel string) bool, []string, error) {
	var paths []string
	for _, arg := range args {
		p := path.Clean(strings.TrimPrefix(filepath.ToSlash(arg), "/"))
		if p == ".." || strings.HasPrefix(p, "../") {
			return nil, nil, Usagef("%s is outside the remote root", arg)
		}
		if p == "." {
			return nil, nil, nil
		}
		paths = append(paths, p)
	}
	if len(paths) == 0 {
		return nil, nil, nil
	}
	return func(rel string) bool {
		return slices.ContainsFunc(paths, func(p string) bool { return rel == p || strings.HasPrefix(rel, p+"/") })
	}, paths, nil
}
