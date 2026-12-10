package deploy

import (
	"fmt"
	"slices"
	"sort"
	"strings"
)

// DeleteLimit asks for an extra confirmation before a push deletes
// unusually many files (ADR 047).
type DeleteLimit struct {
	Files   int // more deletes than this; 0 turns the check off
	Percent int // more than this share of Total; 0 turns the check off
	Total   int // files the target holds; a release target counts its live release
	// Ignore reports paths that never count, such as build output a release
	// target only knows after the build.
	Ignore func(rel string) bool
}

// MinPercentDeletes is how many deletes the percentage check needs at
// least, so a small site can lose one file of five without the extra step.
const MinPercentDeletes = 10

// MassDelete measures a selection's deletes against the limit.
type MassDelete struct {
	Count   int      // real deletes: no renames, no case pairs
	Total   int      // files the target holds, 0 when unknown
	Percent int      // Count of Total, rounded down; 0 without Total
	Over    bool     // the run needs the extra confirmation
	Paths   []string // the counted deletes, sorted
}

// Folders counts the deletes per top folder, the largest first, at most n:
// "app/ 40, src/ 23, 2 more folders".
func (m MassDelete) Folders(n int) string {
	count := map[string]int{}
	for _, p := range m.Paths {
		top, _, ok := strings.Cut(p, "/")
		if ok {
			top += "/"
		} else {
			top = "(top level)"
		}
		count[top]++
	}
	keys := make([]string, 0, len(count))
	for k := range count {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		if count[keys[i]] != count[keys[j]] {
			return count[keys[i]] > count[keys[j]]
		}
		return keys[i] < keys[j]
	})
	var parts []string
	for i, k := range keys {
		if i == n {
			parts = append(parts, fmt.Sprintf("%d more", len(keys)-n))
			break
		}
		parts = append(parts, fmt.Sprintf("%s %d", k, count[k]))
	}
	return strings.Join(parts, ", ")
}

// MassDeleteError refuses a run that deletes unusually many files without
// the extra confirmation (exit 2).
type MassDeleteError struct{ MassDelete }

func (e *MassDeleteError) Error() string {
	return fmt.Sprintf("the run deletes %s; that needs an extra confirmation", e.Describe())
}

// Describe is "63 files (31 % of 200)" or "63 files".
func (m MassDelete) Describe() string {
	s := fmt.Sprintf("%d %s", m.Count, map[bool]string{true: "file", false: "files"}[m.Count == 1])
	if m.Total > 0 {
		s += fmt.Sprintf(" (%d %% of %d)", m.Percent, m.Total)
	}
	return s
}

// MassDelete measures the deletes dels would run against the target's
// limit. A run without a limit is never over it.
func (p *Prepared) MassDelete(dels []Item) MassDelete {
	lim := p.spec.DeleteLimit
	if lim == nil || p.insp == nil {
		return MassDelete{}
	}
	ignore := func(rel string) bool { return lim.Ignore != nil && lim.Ignore(rel) }
	renamed := map[string]bool{}
	for _, it := range append(append([]Item{}, p.uploads...), p.identical...) {
		if it.OldRel != "" {
			renamed[it.OldRel] = true
		}
	}
	var md MassDelete
	var candidates []Item
	for _, it := range dels {
		if it.CaseOf != "" || renamed[it.Rel] || ignore(it.Rel) {
			continue
		}
		candidates = append(candidates, it)
	}
	md.Total = lim.Total
	if rs := p.insp.Release; rs != nil && rs.Sums != nil {
		md.Total = 0
		for rel := range rs.Sums {
			if !ignore(rel) {
				md.Total++
			}
		}
	}
	over := func(n int) bool {
		return lim.Files > 0 && n > lim.Files ||
			lim.Percent > 0 && md.Total > 0 && n >= MinPercentDeletes && n*100 > lim.Percent*md.Total
	}
	if over(len(candidates)) && IsWholeRelease(p.strategy) {
		candidates = p.withoutMoves(candidates) // a release names no renames; same content elsewhere is one
	}
	for _, it := range candidates {
		md.Paths = append(md.Paths, it.Rel)
	}
	sort.Strings(md.Paths)
	md.Count = len(md.Paths)
	if md.Total > 0 {
		md.Percent = md.Count * 100 / md.Total
	}
	md.Over = over(md.Count)
	return md
}

// withoutMoves drops the deletes of a release whose content a new file of
// the release has: moved, not lost.
func (p *Prepared) withoutMoves(dels []Item) []Item {
	p.mu.Lock()
	if p.newSums == nil {
		p.newSums = map[[32]byte]bool{}
		for _, it := range p.uploads {
			if st := p.State(it); !st.Exists && it.Local != "" {
				if _, sum, err := hashFile(it.Local); err == nil {
					p.newSums[sum] = true
				}
			}
		}
	}
	sums := p.newSums
	p.mu.Unlock()
	return slices.DeleteFunc(slices.Clone(dels), func(it Item) bool {
		st := p.State(it)
		return st.Exists && sums[st.Sum]
	})
}
