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
}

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
	LocalDir string // absolute local root mapped to RemoteRoot
	Target   *config.Target
	Ignore   *ignore.Matcher
}

// NewMapper builds the mapper and ignore rules for t: hoist's built-ins,
// the ignore file (default .gitignore) and the target's ignore patterns.
func NewMapper(projectRoot string, t *config.Target) (*Mapper, error) {
	local := t.LocalDir(projectRoot)
	m := ignore.New(projectRoot)
	ignoreFile := t.IgnoreFile
	if ignoreFile == "" {
		ignoreFile = ".gitignore"
	}
	if !filepath.IsAbs(ignoreFile) {
		ignoreFile = filepath.Join(projectRoot, ignoreFile)
	}
	if err := m.AddFile(ignoreFile); err != nil {
		return nil, fmt.Errorf("ignore file: %w", err)
	}
	m.Add(local, t.Ignore...)
	return &Mapper{LocalDir: local, Target: t, Ignore: m}, nil
}

// rel maps an absolute path to the local root, or reports it is outside.
func (m *Mapper) rel(abs string) (string, bool) {
	r, err := filepath.Rel(m.LocalDir, abs)
	if err != nil || r == "." || r == ".." || strings.HasPrefix(r, ".."+string(filepath.Separator)) {
		return "", false
	}
	return filepath.ToSlash(r), true
}

func (m *Mapper) remotePath(rel string) string { return remote.Join(m.Target.RemoteRoot, rel) }

// FromChanges plans git changes. repoRoot is the git toplevel the paths are relative to.
func (m *Mapper) FromChanges(repoRoot string, changes []gitdiff.Change) Plan {
	var p Plan
	for _, c := range changes {
		abs := filepath.Join(repoRoot, filepath.FromSlash(c.Path))
		if c.Kind == gitdiff.Renamed {
			old := filepath.Join(repoRoot, filepath.FromSlash(c.OldPath))
			if rel, ok := m.rel(old); ok && !m.Ignore.Match(old, false) {
				p.Deletes = append(p.Deletes, Item{Op: Delete, Kind: gitdiff.Deleted, Rel: rel, Remote: m.remotePath(rel)})
			}
		}
		rel, ok := m.rel(abs)
		if !ok {
			p.Skipped = append(p.Skipped, Skip{c.Path, "outside local root"})
			continue
		}
		if m.Ignore.Match(abs, false) {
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
			p.Skipped = append(p.Skipped, Skip{c.Path, "not a regular file"})
			continue
		}
		it := Item{Op: Upload, Kind: c.Kind, Rel: rel, Local: abs, Remote: m.remotePath(rel), Size: fi.Size()}
		if c.Kind == gitdiff.Renamed {
			if oldRel, ok := m.rel(filepath.Join(repoRoot, filepath.FromSlash(c.OldPath))); ok {
				it.OldRel = oldRel
			}
		}
		p.Uploads = append(p.Uploads, it)
	}
	sortPlan(&p)
	return p
}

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
		p.Uploads = append(p.Uploads, Item{Op: Upload, Kind: gitdiff.Modified, Rel: rel, Local: abs, Remote: m.remotePath(rel), Size: fi.Size()})
	}
	for _, arg := range paths {
		abs, err := filepath.Abs(arg)
		if err != nil {
			return Plan{}, err
		}
		fi, err := os.Stat(abs)
		if err != nil {
			return Plan{}, fmt.Errorf("%s: %w", arg, err)
		}
		if !fi.IsDir() {
			if m.Ignore.Match(abs, false) {
				p.Skipped = append(p.Skipped, Skip{arg, "ignored"})
				continue
			}
			add(abs, fi)
			continue
		}
		err = filepath.WalkDir(abs, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if m.Ignore.Match(path, d.IsDir()) {
				if d.IsDir() {
					return filepath.SkipDir
				}
				return nil
			}
			if d.Type().IsRegular() {
				info, err := d.Info()
				if err != nil {
					return err
				}
				add(path, info)
			}
			return nil
		})
		if err != nil {
			return Plan{}, err
		}
	}
	sortPlan(&p)
	return p, nil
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
