package deploy

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"slices"
	"sort"
	"strings"

	"github.com/rasalas/hoist/internal/gitdiff"
	"github.com/rasalas/hoist/internal/meta"
	"github.com/rasalas/hoist/internal/remote"
)

// Ignored copies (ADR 055) are files on the server that git tracks and the
// target's own ignore patterns keep back: an earlier push left them there.

// IgnoredItem maps a local path, which need not exist, to the delete of its
// ignored copy. ok is true only when the target's own ignore patterns
// exclude the path: not for the ignore file alone, for paths an include
// pattern names, for hoist's own or for paths outside the local root.
func (m *Mapper) IgnoredItem(abs string) (Item, bool) {
	rel, ok := m.rel(abs)
	if !ok || meta.IsReserved(rel) || m.builtin.Match(abs, false) || !m.TargetIgnores(abs) || !m.Excluded(abs, false) {
		return Item{}, false
	}
	if m.include != nil && m.include.Match(abs, false) {
		return Item{}, false
	}
	return Item{Op: Delete, Kind: gitdiff.Deleted, Rel: rel, Remote: m.remotePath(rel), Ignored: true}, true
}

// TargetIgnores reports whether the target's own ignore patterns match a file.
func (m *Mapper) TargetIgnores(abs string) bool { return m.targetIg.Match(abs, false) }

// FileIgnores reports whether the ignore file (.gitignore) matches a file.
func (m *Mapper) FileIgnores(abs string) bool { return m.fileIg.Match(abs, false) }

// IgnoredSearch is what FindIgnored looks for.
type IgnoredSearch struct {
	Root       string // the target's live root
	Candidates []Item // from Mapper.IgnoredItem
	// Deployed are the paths hoist deploys, or did at the last push. A server
	// that folds case may hold one of them under a candidate's name.
	Deployed []string
	// Matches reports paths the ignore patterns cover, to count the files
	// next to the copies that are not from git.
	Matches func(rel string) bool
}

// IgnoredCopies is what FindIgnored found.
type IgnoredCopies struct {
	Found   []Item // candidates on the server, sizes as listed
	Clashes []CaseClash
	// Others are files in the listed folders that the patterns cover and git does not know.
	Others int
}

// CaseClash is a candidate left alone because the server may treat it and a
// deployed path as one file.
type CaseClash struct{ Rel, Deployed string }

// FindIgnored looks for the candidates on the server. It lists only the
// folders that can hold one and takes names as listed: "Docs/a.md" is never
// found as "docs/a.md", and links are not followed.
func FindIgnored(ctx context.Context, c remote.Client, s IgnoredSearch) (IgnoredCopies, error) {
	var out IgnoredCopies
	if len(s.Candidates) == 0 {
		return out, nil
	}
	byRel, folders := map[string]Item{}, map[string]bool{}
	for _, it := range s.Candidates {
		byRel[it.Rel] = it
		for d := path.Dir(it.Rel); d != "."; d = path.Dir(d) {
			folders[d] = true
		}
	}
	l := lister{c: c, root: s.Root, seen: map[string][]remote.Entry{}}
	var walk func(dir string) error
	walk = func(dir string) error {
		entries, err := l.list(ctx, dir)
		if err != nil {
			return err
		}
		for _, e := range entries {
			rel := path.Join(dir, e.Name)
			if e.Name == "." || e.Name == ".." || e.IsLink {
				continue
			}
			if e.IsDir {
				if folders[rel] {
					if err := walk(rel); err != nil {
						return err
					}
				}
				continue
			}
			if it, ok := byRel[rel]; ok {
				it.Size = e.Size
				out.Found = append(out.Found, it)
			} else if s.Matches != nil && !meta.IsReserved(rel) && s.Matches(rel) {
				out.Others++
			}
		}
		return nil
	}
	if err := walk("."); err != nil {
		return IgnoredCopies{}, err
	}
	if err := out.splitClashes(ctx, &l, s); err != nil {
		return IgnoredCopies{}, err
	}
	sort.Slice(out.Found, func(i, j int) bool { return out.Found[i].Rel < out.Found[j].Rel })
	return out, nil
}

// splitClashes takes out the copies whose name differs only in case from a
// deployed path, unless the listings show two files or the other is absent.
func (o *IgnoredCopies) splitClashes(ctx context.Context, l *lister, s IgnoredSearch) error {
	twins := map[string][]string{}
	for _, rel := range s.Deployed {
		k := strings.ToLower(rel)
		if !slices.Contains(twins[k], rel) {
			twins[k] = append(twins[k], rel)
		}
	}
	var keep []Item
	for _, it := range o.Found {
		clash := ""
		for _, twin := range twins[strings.ToLower(it.Rel)] {
			if twin == it.Rel {
				continue
			}
			apart, err := l.apart(ctx, twin)
			if err != nil {
				return err
			}
			if !apart {
				clash = twin
				break
			}
		}
		if clash != "" {
			o.Clashes = append(o.Clashes, CaseClash{Rel: it.Rel, Deployed: clash})
			continue
		}
		keep = append(keep, it)
	}
	o.Found = keep
	sort.Slice(o.Clashes, func(i, j int) bool { return o.Clashes[i].Rel < o.Clashes[j].Rel })
	return nil
}

// lister caches the listings below root, by folder relative to it.
type lister struct {
	c    remote.Client
	root string
	seen map[string][]remote.Entry
}

// list returns a folder's entries; a missing folder has none.
func (l *lister) list(ctx context.Context, dir string) ([]remote.Entry, error) {
	if es, ok := l.seen[dir]; ok {
		return es, nil
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	p := l.root
	if dir != "." {
		p = remote.Join(l.root, dir)
	}
	es, err := l.c.List(ctx, p)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("list %s: %w", p, err)
	}
	l.seen[dir] = es
	return es, nil
}

// apart reports whether rel is listed under its exact name at every level,
// or is not on the server at all.
func (l *lister) apart(ctx context.Context, rel string) (bool, error) {
	exact, dir := true, "."
	for _, name := range strings.Split(rel, "/") {
		es, err := l.list(ctx, dir)
		if err != nil {
			return false, err
		}
		if !hasName(es, name) {
			exact = false
			break
		}
		dir = path.Join(dir, name)
	}
	if exact {
		return true, nil
	}
	_, err := l.c.Stat(ctx, remote.Join(l.root, rel))
	if errors.Is(err, fs.ErrNotExist) {
		return true, nil
	}
	return false, err
}

// keepsFolder reports whether a file exists only to keep its folder in git:
// the site may need that folder, so it stays when the file goes.
func keepsFolder(name string) bool {
	return name == ".gitkeep" || name == ".keep" || name == ".gitignore"
}
