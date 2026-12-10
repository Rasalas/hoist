package deploy

import (
	"context"
	"fmt"
	"path"
	"sort"
	"strings"

	"github.com/rasalas/hoist/internal/gitdiff"
	"github.com/rasalas/hoist/internal/meta"
	"github.com/rasalas/hoist/internal/remote"
)

// pairCaseRenames marks the deletes of a plan whose path differs from an
// upload's only in case: git's view of a case-only rename.
func pairCaseRenames(p *Plan) {
	byFold := map[string]string{}
	for _, u := range p.Uploads {
		byFold[strings.ToLower(u.Remote)] = u.Rel
	}
	for i, d := range p.Deletes {
		if rel, ok := byFold[strings.ToLower(d.Remote)]; ok && rel != d.Rel {
			p.Deletes[i].CaseOf = rel
		}
	}
}

// casePairs keeps the deletes that belong to case-only renames.
func casePairs(dels []Item) []Item {
	var out []Item
	for _, d := range dels {
		if d.CaseOf != "" {
			out = append(out, d)
		}
	}
	return out
}

// withPartners drops case-rename deletes whose upload is not selected:
// without the new name, removing the old one removes the file.
func withPartners(dels, ups []Item) []Item {
	sel := map[string]bool{}
	for _, u := range ups {
		sel[u.Rel] = true
	}
	var out []Item
	for _, d := range dels {
		if d.CaseOf == "" || sel[d.CaseOf] {
			out = append(out, d)
		}
	}
	return out
}

// pairCaseTwins looks in the listed folders for server files that differ
// from an upload only in case. One the local tree no longer has becomes a
// paired delete (inspected and backed up like the rest); any other is a
// clash. Uploads that differ from each other only in case clash as well.
func (in *Inspection) pairCaseTwins(ctx context.Context, c remote.Client, spec Spec, dir string) error {
	planned := map[string]bool{}
	for _, st := range in.States {
		planned[st.Item.Remote] = true
	}
	ups := map[string]string{} // folded remote path → rel
	var twins []Item
	for _, it := range spec.Uploads {
		if prev, ok := ups[strings.ToLower(it.Remote)]; ok && prev != it.Rel {
			in.CaseClashes = append(in.CaseClashes, prev+" and "+it.Rel)
		}
		ups[strings.ToLower(it.Remote)] = it.Rel
		folder, name := path.Dir(it.Remote), path.Base(it.Remote)
		entries, ok := in.listed[folder]
		st, _ := in.State(it.Remote)
		if !ok || !hasName(entries, name) && st.Exists {
			continue // a new folder, or the server matched the name case-insensitively
		}
		for _, e := range entries {
			if e.IsDir || e.Name == name || !strings.EqualFold(e.Name, name) || meta.IsReserved(e.Name) || planned[e.Path] {
				continue
			}
			rel := path.Join(path.Dir(it.Rel), e.Name)
			if spec.CaseTwin == nil || st.Same || !spec.CaseTwin(rel) {
				in.CaseClashes = append(in.CaseClashes, rel+" and "+it.Rel)
				continue
			}
			planned[e.Path] = true
			twins = append(twins, Item{Op: Delete, Kind: gitdiff.Deleted, Rel: rel, Remote: e.Path, CaseOf: it.Rel})
		}
	}
	if len(twins) == 0 {
		return nil
	}
	// Backup names are chosen over every item, so a twin cannot collide with
	// an upload's copy on a case-insensitive disk.
	all := append(append([]Item{}, itemsOf(in.States)...), twins...)
	names := savedNames(all)
	base := spec.Base
	if base != nil {
		// A twin the base does not know is not drift: git never had that name.
		base = func(it Item) (Expect, error) {
			e, err := spec.Base(it)
			if err != nil || !e.Exists {
				return Expect{}, err
			}
			return e, nil
		}
	}
	for k, it := range twins {
		st, err := inspectOne(ctx, c, it, base, dir, names[len(in.States)+k])
		if err != nil {
			return err
		}
		in.byRemote[it.Remote] = len(in.States)
		in.States = append(in.States, st)
	}
	in.Paired = twins
	sort.SliceStable(in.Paired, func(i, j int) bool { return in.Paired[i].Rel < in.Paired[j].Rel })
	return nil
}

func hasName(entries []remote.Entry, name string) bool {
	for _, e := range entries {
		if e.Name == name {
			return true
		}
	}
	return false
}

func itemsOf(states []State) []Item {
	out := make([]Item, len(states))
	for i, st := range states {
		out[i] = st.Item
	}
	return out
}

// caseApart reports whether a case-rename delete and its upload are two
// files on the server: every level of both paths is listed under its exact
// name. A server that folds case shows only one, and then the delete would
// remove the new file.
func (r *runner) caseApart(it Item, uploads []Item) (bool, error) {
	var partner string
	for _, u := range uploads {
		if u.Rel == it.CaseOf {
			partner = u.Remote
		}
	}
	if partner == "" {
		return false, nil
	}
	listings := map[string][]remote.Entry{}
	for _, p := range []string{it.Remote, partner} {
		ok, err := r.listedExactly(p, listings)
		if err != nil || !ok {
			return false, err
		}
	}
	return true, nil
}

// listedExactly checks each level of p below the remote root by listing its parent.
func (r *runner) listedExactly(p string, listings map[string][]remote.Entry) (bool, error) {
	root := path.Clean(r.job.RemoteRoot)
	for cur := path.Clean(p); cur != root && cur != "." && cur != "/" && cur != ""; cur = path.Dir(cur) {
		parent := path.Dir(cur)
		entries, ok := listings[parent]
		if !ok {
			var err error
			if entries, err = r.c.List(r.live, parent); err != nil {
				return false, fmt.Errorf("list %s: %w", parent, err)
			}
			listings[parent] = entries
		}
		if !hasName(entries, path.Base(cur)) {
			return false, nil
		}
	}
	return true, nil
}
