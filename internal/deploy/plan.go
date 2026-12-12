// Package deploy turns changed files into remote operations and runs them.
package deploy

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/rasalas/hoist/internal/config"
	"github.com/rasalas/hoist/internal/gitdiff"
	"github.com/rasalas/hoist/internal/ignore"
	"github.com/rasalas/hoist/internal/remote"
)

// Op is what happens to a remote file.
type Op int

const (
	Upload Op = iota
	Delete
)

func (o Op) String() string {
	if o == Delete {
		return "DELETE"
	}
	return "UPLOAD"
}

// Item is one planned remote operation.
type Item struct {
	Op     Op
	Kind   gitdiff.Kind // A, M, R for uploads; D for deletes
	Rel    string       // path below the local root, slash-separated
	OldRel string       // previous path of a rename
	Local  string       // absolute local path (uploads)
	Remote string       // remote path
	Size   int64
	// Include marks a file deployed through an include pattern: git has no
	// history for it, so it is never drift-checked.
	Include bool
	// CaseOf marks a delete that belongs to a case-only rename: the Rel of the
	// upload that replaces it. It runs with that upload, armed or not (ADR 032).
	CaseOf string
	// Risky is the pattern that makes an upload risky (ADR 033), or "".
	Risky string
	// Overlay marks an item a push adds because the deploy marker records the
	// path as uploaded uncommitted (ADR 036). Such a delete runs only when a
	// person selects it in the review.
	Overlay bool
	// Pulled marks an upload a push adds because hoist pull merged the
	// server's version into the working-tree file (ADR 045).
	Pulled bool
	// Ignored marks the delete of an ignored copy (hoist clean --ignored, ADR 055).
	Ignored bool
	// Gone marks an ignored copy that the current commit no longer has; like
	// Overlay, it runs only when a person selects it.
	Gone bool
}

// ByHand reports whether only a person may select the delete, on its own row.
func (it Item) ByHand() bool { return it.Op == Delete && (it.Overlay || it.Gone) }

// Skip is a change that will not be deployed.
type Skip struct {
	Path   string
	Reason string
}

// Plan lists uploads and delete candidates. Deletes only run when requested.
type Plan struct {
	Uploads []Item
	Deletes []Item
	Skipped []Skip
}

// UploadBytes sums the size of all uploads.
func (p Plan) UploadBytes() int64 {
	var n int64
	for _, it := range p.Uploads {
		n += it.Size
	}
	return n
}

// Empty reports whether there is nothing to upload or delete.
func (p Plan) Empty() bool { return len(p.Uploads) == 0 && len(p.Deletes) == 0 }

// Mapper resolves local paths for one target.
type Mapper struct {
	LocalDir string // absolute local root mapped to the target's LiveRoot
	Target   *config.Target

	all      *ignore.Matcher // built-ins, ignore file, target ignore
	builtin  *ignore.Matcher // .git, .vscode, .hoist
	targetIg *ignore.Matcher // the target's ignore patterns alone
	fileIg   *ignore.Matcher // the ignore file alone
	include  *ignore.Matcher // nil without include patterns
	// includeDirs are literal leading directories of anchored include
	// patterns; includeAnywhere is set by unanchored ones.
	includeDirs     []string
	includeAnywhere bool
	risky           riskRules
	allowConflicts  *ignore.Matcher
}

// NewMapper builds the mapper and ignore rules for t: hoist's built-ins,
// the ignore file (default .gitignore), the target's ignore patterns, and
// include patterns that win over the ignore file but not over the rest.
func NewMapper(projectRoot string, t *config.Target) (*Mapper, error) {
	local := t.LocalDir(projectRoot)
	all := ignore.New(projectRoot)
	ignoreFile := t.IgnoreFile
	if ignoreFile == "" {
		ignoreFile = ".gitignore"
	}
	if !filepath.IsAbs(ignoreFile) {
		ignoreFile = filepath.Join(projectRoot, ignoreFile)
	}
	fileIg := &ignore.Matcher{}
	for _, ig := range []*ignore.Matcher{all, fileIg} {
		if err := ig.AddFile(ignoreFile); err != nil {
			return nil, fmt.Errorf("ignore file: %w", err)
		}
	}
	all.Add(local, t.Ignore...)
	m := &Mapper{LocalDir: local, Target: t, all: all, builtin: ignore.New(projectRoot), targetIg: &ignore.Matcher{}, fileIg: fileIg}
	m.targetIg.Add(local, t.Ignore...)
	m.risky = newRiskRules(local, t.Risky, t.AllowRisky)
	m.allowConflicts = &ignore.Matcher{}
	m.allowConflicts.Add(local, t.AllowConflictMarkers...)
	if len(t.Include) > 0 {
		m.include = &ignore.Matcher{}
		m.include.Add(local, t.Include...)
		for _, p := range t.Include {
			p = strings.TrimSpace(p)
			if p == "" || strings.HasPrefix(p, "#") || strings.HasPrefix(p, "!") {
				continue
			}
			dir, anchored := literalDir(p)
			if !anchored {
				m.includeAnywhere = true
				continue
			}
			m.includeDirs = append(m.includeDirs, dir)
		}
	}
	return m, nil
}

// literalDir returns the glob-free leading directories of a gitignore pattern
// and whether the pattern is anchored to its base directory.
func literalDir(p string) (string, bool) {
	p = strings.TrimSuffix(p, "/")
	if !strings.Contains(p, "/") || strings.HasPrefix(p, "**") {
		return "", false
	}
	segs := strings.Split(strings.TrimPrefix(p, "/"), "/")
	var lit []string
	for _, s := range segs[:len(segs)-1] {
		if strings.ContainsAny(s, "*?[\\") {
			break
		}
		lit = append(lit, s)
	}
	return strings.Join(lit, "/"), true
}

// Excluded reports whether the absolute path must not be deployed.
func (m *Mapper) Excluded(abs string, isDir bool) bool {
	if m.builtin.Match(abs, isDir) {
		return true
	}
	if !m.all.Match(abs, isDir) {
		return false
	}
	return !(m.include != nil && m.include.Match(abs, isDir) && !m.targetIg.Match(abs, isDir))
}

// Builtin reports whether a path is one hoist never deploys or downloads
// into: .git, .vscode and .hoist.
func (m *Mapper) Builtin(abs string, isDir bool) bool { return m.builtin.Match(abs, isDir) }

// Included reports whether a file is deployed only because an include
// pattern overrides the ignore file. git has no history for such files.
func (m *Mapper) Included(abs string) bool {
	return m.all.Match(abs, false) && !m.Excluded(abs, false)
}

// enter reports whether a directory walk has to look inside dir: it is not
// excluded, or an include pattern may match something below it.
func (m *Mapper) enter(dir string) bool {
	if !m.Excluded(dir, true) {
		return true
	}
	if m.include == nil || m.builtin.Match(dir, true) || m.targetIg.Match(dir, true) {
		return false
	}
	if m.includeAnywhere {
		return true
	}
	rel, ok := m.rel(dir)
	if !ok {
		return false
	}
	for _, d := range m.includeDirs {
		if d == "" || d == rel || strings.HasPrefix(d, rel+"/") || strings.HasPrefix(rel, d+"/") {
			return true
		}
	}
	return false
}

// SkipsDir reports whether nothing below the directory is ever deployed.
func (m *Mapper) SkipsDir(abs string) bool { return !m.enter(abs) }

// rel maps an absolute path to the local root, or reports it is outside.
func (m *Mapper) rel(abs string) (string, bool) {
	r, err := filepath.Rel(m.LocalDir, abs)
	if err != nil || r == "." || r == ".." || strings.HasPrefix(r, ".."+string(filepath.Separator)) {
		return "", false
	}
	return filepath.ToSlash(r), true
}

func (m *Mapper) remotePath(rel string) string { return remote.Join(m.Target.LiveRoot(), rel) }

// PathItem maps a local path, which need not exist, to an upload item; ok is
// false outside the local root or for ignored paths.
func (m *Mapper) PathItem(abs string) (Item, bool) {
	rel, ok := m.rel(abs)
	if !ok || rel == "." || m.Excluded(abs, false) {
		return Item{}, false
	}
	return Item{Op: Upload, Kind: gitdiff.Modified, Rel: rel, Local: abs, Remote: m.remotePath(rel), Risky: m.Risk(abs)}, true
}

// FromChanges plans git changes. repoRoot is the git toplevel the paths are relative to.
func (m *Mapper) FromChanges(repoRoot string, changes []gitdiff.Change) Plan {
	var p Plan
	for _, c := range changes {
		abs := filepath.Join(repoRoot, filepath.FromSlash(c.Path))
		if c.Kind == gitdiff.Renamed {
			old := filepath.Join(repoRoot, filepath.FromSlash(c.OldPath))
			if rel, ok := m.rel(old); ok && !m.Excluded(old, false) {
				p.Deletes = append(p.Deletes, Item{Op: Delete, Kind: gitdiff.Deleted, Rel: rel, Remote: m.remotePath(rel)})
			}
		}
		rel, ok := m.rel(abs)
		if !ok {
			p.Skipped = append(p.Skipped, Skip{c.Path, "outside local root"})
			continue
		}
		if m.Excluded(abs, false) {
			p.Skipped = append(p.Skipped, Skip{c.Path, "ignored"})
			continue
		}
		if c.Kind == gitdiff.Deleted {
			p.Deletes = append(p.Deletes, Item{Op: Delete, Kind: gitdiff.Deleted, Rel: rel, Remote: m.remotePath(rel)})
			continue
		}
		fi, err := os.Lstat(abs)
		switch {
		case err != nil:
			p.Skipped = append(p.Skipped, Skip{c.Path, "missing in working tree"})
			continue
		case !fi.Mode().IsRegular():
			p.Skipped = append(p.Skipped, Skip{c.Path, notRegular(fi.Mode())})
			continue
		}
		it := Item{Op: Upload, Kind: c.Kind, Rel: rel, Local: abs, Remote: m.remotePath(rel), Size: fi.Size(), Risky: m.Risk(abs)}
		if c.Kind == gitdiff.Renamed {
			if oldRel, ok := m.rel(filepath.Join(repoRoot, filepath.FromSlash(c.OldPath))); ok {
				it.OldRel = oldRel
			}
		}
		p.Uploads = append(p.Uploads, it)
	}
	pairCaseRenames(&p)
	sortPlan(&p)
	return p
}

// CaseTwin reports whether rel, a server path that differs from a planned
// upload only in case, is gone from the local tree under its exact name and
// not excluded: a stale name a case-only rename left behind (Spec.CaseTwin).
func (m *Mapper) CaseTwin(rel string) bool {
	if m.Excluded(filepath.Join(m.LocalDir, filepath.FromSlash(rel)), false) {
		return false
	}
	dir := m.LocalDir
	for _, part := range strings.Split(rel, "/") {
		entries, err := os.ReadDir(dir)
		if err != nil {
			return false
		}
		found := false
		for _, e := range entries {
			if e.Name() == part {
				found = true
				break
			}
		}
		if !found {
			return true
		}
		dir = filepath.Join(dir, part)
	}
	return false
}

// notRegular is the skip reason for a symlink, socket, device or pipe.
func notRegular(mode fs.FileMode) string {
	if mode&fs.ModeSymlink != 0 {
		return "symbolic link"
	}
	return "not a regular file"
}

// All plans an upload of every deployable file below the local root.
func (m *Mapper) All() (Plan, error) { return m.FromPaths([]string{m.LocalDir}) }

// FromPaths plans uploads of explicit files or directories (walked recursively).
func (m *Mapper) FromPaths(paths []string) (Plan, error) {
	var p Plan
	seen := map[string]bool{}
	add := func(abs string, fi fs.FileInfo) {
		rel, ok := m.rel(abs)
		if !ok {
			p.Skipped = append(p.Skipped, Skip{abs, "outside local root"})
			return
		}
		if seen[rel] {
			return
		}
		seen[rel] = true
		p.Uploads = append(p.Uploads, Item{Op: Upload, Kind: gitdiff.Modified, Rel: rel, Local: abs, Remote: m.remotePath(rel), Size: fi.Size(), Risky: m.Risk(abs)})
	}
	for _, arg := range paths {
		abs, err := filepath.Abs(arg)
		if err != nil {
			return Plan{}, err
		}
		fi, err := os.Lstat(abs)
		if err != nil {
			return Plan{}, fmt.Errorf("%s: %w", arg, err)
		}
		if !fi.IsDir() {
			shown := arg
			if rel, ok := m.rel(abs); ok {
				shown = rel
			}
			switch {
			case m.Excluded(abs, false):
				p.Skipped = append(p.Skipped, Skip{shown, "ignored"})
			case !fi.Mode().IsRegular():
				p.Skipped = append(p.Skipped, Skip{shown, notRegular(fi.Mode())})
			default:
				add(abs, fi)
			}
			continue
		}
		err = filepath.WalkDir(abs, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() {
				if path != abs && !m.enter(path) {
					return filepath.SkipDir
				}
				return nil
			}
			if m.Excluded(path, false) {
				return nil
			}
			if !d.Type().IsRegular() {
				if rel, ok := m.rel(path); ok {
					p.Skipped = append(p.Skipped, Skip{rel, notRegular(d.Type())})
				}
				return nil
			}
			info, err := d.Info()
			if err != nil {
				return err
			}
			add(path, info)
			return nil
		})
		if err != nil {
			return Plan{}, err
		}
	}
	sortPlan(&p)
	return p, nil
}

// Includes lists the files deployed only because an include pattern overrides
// the ignore file, limited to paths when given.
func (m *Mapper) Includes(paths []string) ([]Item, error) {
	if m.include == nil {
		return nil, nil
	}
	all, err := m.All()
	if err != nil {
		return nil, err
	}
	if len(paths) > 0 {
		if all, err = m.Restrict(all, paths); err != nil {
			return nil, err
		}
	}
	var out []Item
	for _, it := range all.Uploads {
		if m.Included(it.Local) {
			it.Include = true
			out = append(out, it)
		}
	}
	return out, nil
}

// Restrict keeps only items at or below one of the given paths.
func (m *Mapper) Restrict(p Plan, paths []string) (Plan, error) {
	var prefixes []string
	for _, arg := range paths {
		abs, err := filepath.Abs(arg)
		if err != nil {
			return Plan{}, err
		}
		rel, ok := m.rel(abs)
		if !ok {
			if abs == m.LocalDir {
				return p, nil
			}
			return Plan{}, fmt.Errorf("%s is outside the local root %s", arg, m.LocalDir)
		}
		prefixes = append(prefixes, rel)
	}
	keep := func(rel string) bool {
		for _, pre := range prefixes {
			if rel == pre || strings.HasPrefix(rel, pre+"/") {
				return true
			}
		}
		return false
	}
	out := Plan{Skipped: p.Skipped}
	for _, it := range p.Uploads {
		if keep(it.Rel) {
			out.Uploads = append(out.Uploads, it)
		}
	}
	for _, it := range p.Deletes {
		if keep(it.Rel) {
			out.Deletes = append(out.Deletes, it)
		}
	}
	return out, nil
}

func sortPlan(p *Plan) {
	sort.SliceStable(p.Uploads, func(i, j int) bool { return p.Uploads[i].Rel < p.Uploads[j].Rel })
	sort.SliceStable(p.Deletes, func(i, j int) bool { return p.Deletes[i].Rel < p.Deletes[j].Rel })
}
