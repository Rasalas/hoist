package app

import (
	"fmt"
	"maps"
	"path/filepath"
	"slices"

	"github.com/rasalas/hoist/internal/deploy"
)

// ConflictFile is an upload with unresolved conflict markers (ADR 058).
type ConflictFile struct {
	Path string
	Line int // of the first conflict block
}

// allowConflictsHint is how a file that is meant to contain markers gets through.
const allowConflictsHint = "a file that contains them on purpose: --allow-conflict-markers, or allow_conflict_markers in the config"

// checkConflicts is Spec.Conflicts of a push: every file the target does not
// allow conflict markers in.
func (pl *planned) checkConflicts(it deploy.Item) bool { return !pl.mapper.ConflictsAllowed(it.Rel) }

func conflictTitle(n int) string {
	return fmt.Sprintf("%d %s unresolved conflict markers", n, plural(n, "file has", "files have"))
}

// conflictNotes name the files and lines.
func conflictNotes(files []ConflictFile) []Note {
	var notes []Note
	for i, f := range files {
		if i == 10 {
			notes = append(notes, muted(fmt.Sprintf("and %d more", len(files)-10)))
			break
		}
		notes = append(notes, badNote(fmt.Sprintf("%s  line %d", f.Path, f.Line)))
	}
	return notes
}

func conflictFiles(files []deploy.ConflictFile) []ConflictFile {
	var out []ConflictFile
	for _, f := range files {
		out = append(out, ConflictFile{Path: f.Item.Rel, Line: f.Line})
	}
	return out
}

// reportConflicts explains uploads the gate refused for their conflict
// markers; nothing ran (exit 2).
func (f *flow) reportConflicts(e *deploy.ConflictError) error {
	f.rep.Result = "conflict"
	notes := append(conflictNotes(conflictFiles(e.Files)), muted("nothing was changed"), textNote(f.resolveHint(e.Files)))
	var pulled []string
	for _, c := range e.Files {
		if f.pl != nil && f.pl.pulled[c.Item.Rel].Marked != "" {
			pulled = append(pulled, c.Item.Rel)
		}
	}
	if len(pulled) > 0 {
		notes = append(notes, textNote("or "+f.pl.sides(pulled...)))
	}
	f.a.emit(Message{Kind: MessageFail, Title: []string{conflictTitle(len(e.Files))}, Notes: append(notes, muted(allowConflictsHint))})
	return Silent(ExitUsage)
}

// resolveHint says what to do about the files, then to run the command again.
func (f *flow) resolveHint(files []deploy.ConflictFile) string {
	what := "resolve the markers in the " + plural(len(files), "file", "files")
	for _, c := range files {
		if f.committed != nil && f.committed(c.Item.Rel) {
			what += " and commit, or push the working tree with -u"
			return what
		}
	}
	return what + ", then run hoist " + f.command + " again"
}

// buildConflicts reports a build whose output has conflict markers: the
// release was not uploaded.
func (f *flow) buildConflicts(e *deploy.ConflictError) {
	f.rep.Result = "conflict"
	f.rep.Conflicts = conflictFiles(e.Files)
	notes := append(conflictNotes(f.rep.Conflicts), muted("nothing was uploaded; the live release was not touched"),
		textNote("resolve the markers in the files the build reads, then push again"), muted(allowConflictsHint))
	f.a.emit(Message{Kind: MessageFail, Title: []string{"Stopped after the build: " + conflictTitle(len(e.Files))}, Notes: notes})
}

// local is the working-tree file of a path below the local root, as a person
// would type it.
func (pl *planned) local(rel string) string {
	return pl.app.RelPath(filepath.Join(pl.mapper.LocalDir, filepath.FromSlash(rel)))
}

// pulledConflicts are the files hoist pull left conflict markers in that the
// rows of plan do not show; a push adds them from the pulled record.
func (pl *planned) pulledConflicts(plan Plan) ([]ConflictFile, error) {
	if pl.mode == modePaths {
		return nil, nil
	}
	if err := pl.loadPulled(); err != nil {
		return nil, err
	}
	var out []ConflictFile
	for _, rel := range slices.Sorted(maps.Keys(pl.pulled)) {
		if slices.ContainsFunc(plan.Files, func(f File) bool { return f.Path == rel }) {
			continue
		}
		if line := pl.unresolved(rel, pl.pulled[rel]); line > 0 {
			out = append(out, ConflictFile{Path: rel, Line: line})
		}
	}
	return out, nil
}
