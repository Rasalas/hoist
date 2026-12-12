package deploy

import (
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"slices"
	"strings"

	"github.com/rasalas/hoist/internal/conflict"
)

// ConflictFile is an upload with unresolved conflict markers (ADR 058).
type ConflictFile struct {
	Item Item
	Line int // of the first conflict block
}

// ConflictError refuses uploads with unresolved conflict markers (exit 2).
type ConflictError struct{ Files []ConflictFile }

func (e *ConflictError) Error() string {
	f := e.Files[0]
	if n := len(e.Files); n > 1 {
		return fmt.Sprintf("unresolved conflict markers in %s, line %d, and %d more", f.Item.Rel, f.Line, n-1)
	}
	return fmt.Sprintf("unresolved conflict markers in %s, line %d", f.Item.Rel, f.Line)
}

// ConflictsAllowed reports whether the target allows conflict markers in rel.
func (m *Mapper) ConflictsAllowed(rel string) bool {
	return m.allowConflicts.Match(filepath.Join(m.LocalDir, filepath.FromSlash(rel)), false)
}

// findConflicts completes State.Conflict of the uploads: files the server
// lacks were not read yet, and files that checked leaves out count as clean.
func (in *Inspection) findConflicts(checked func(Item) bool) error {
	for i := range in.States {
		st := &in.States[i]
		switch {
		case st.Item.Op != Upload || st.Same:
		case checked == nil || !checked(st.Item):
			st.Conflict = 0
		case !st.Exists:
			if err := st.scan(); err != nil {
				return err
			}
		}
	}
	return nil
}

func (st *State) scan() error {
	line, err := conflict.File(st.Item.Local)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("read %s: %w", st.Item.Rel, err)
	}
	st.Conflict = line
	return nil
}

// Conflicts lists the uploads of a selection with unresolved conflict markers.
func (p *Prepared) Conflicts(ups []Item) []ConflictFile {
	var out []ConflictFile
	for _, it := range ups {
		if st := p.State(it); st.Conflict > 0 {
			out = append(out, ConflictFile{Item: it, Line: st.Conflict})
		}
	}
	return out
}

// buildConflicts checks what the build of a release made; the gate saw only
// the files that went into it. Files the live release has are no upload.
func (r *releaseRun) buildConflicts(tree map[string]treeFile) error {
	if r.job.Conflicts == nil {
		return nil
	}
	var bad []ConflictFile
	for rel, f := range tree {
		if f.conflict > 0 && r.rs.Sums[rel] != f.sum && r.job.Conflicts(f.item) {
			bad = append(bad, ConflictFile{Item: f.item, Line: f.conflict})
		}
	}
	if len(bad) == 0 {
		return nil
	}
	slices.SortFunc(bad, func(a, b ConflictFile) int { return strings.Compare(a.Item.Rel, b.Item.Rel) })
	return &ConflictError{Files: bad}
}
