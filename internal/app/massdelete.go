package app

import (
	"fmt"
	"path/filepath"

	"github.com/rasalas/hoist/internal/deploy"
)

// deleteLimit is the limit of a filephase push (ADR 047). The target holds
// the files of the deploy marker's commit and the recorded include files.
func (pl *planned) deleteLimit() *deploy.DeleteLimit {
	files, percent := pl.sess.Target.DeleteLimits()
	if files == 0 && percent == 0 {
		return nil
	}
	lim := &deploy.DeleteLimit{Files: files, Percent: percent}
	if percent == 0 || pl.repo == nil || pl.marker == nil || !pl.repo.HasCommit(pl.marker.Commit) {
		return lim
	}
	tree, err := pl.repo.Tree(pl.marker.Commit)
	if err != nil {
		return lim
	}
	for _, tf := range tree {
		if _, ok := pl.mapper.PathItem(filepath.Join(pl.repo.Root, filepath.FromSlash(tf.Path))); ok {
			lim.Total++
		}
	}
	if inc := pl.state.Includes; inc != nil {
		lim.Total += len(inc.Files)
	}
	return lim
}

// releaseDeleteLimit is the limit of a release push; the gate counts the
// live release. Build output is ignored by git and only known after the build.
func releaseDeleteLimit(pl *planned) *deploy.DeleteLimit {
	files, percent := pl.sess.Target.DeleteLimits()
	if files == 0 && percent == 0 {
		return nil
	}
	lim := &deploy.DeleteLimit{Files: files, Percent: percent}
	if b := pl.sess.Target.Build; b != nil && len(b.Tasks) > 0 {
		m := pl.mapper
		lim.Ignore = func(rel string) bool { return m.Excluded(filepath.Join(m.LocalDir, filepath.FromSlash(rel)), false) }
	}
	return lim
}

// massDelete measures the deletes of a selection; nil runs the default one.
func (f *flow) massDelete(sel []bool) deploy.MassDelete {
	if f.o.prep == nil || f.o.spec.DeleteLimit == nil {
		return deploy.MassDelete{}
	}
	var dels []deploy.Item
	if f.whole {
		dels = f.o.deletes()
	} else {
		_, dels = f.selection(make([]bool, len(f.o.uploads())), sel)
	}
	return f.o.prep.MassDelete(dels)
}

// massNotes warn on the plan card about unusually many deletes.
func (f *flow) massNotes(md deploy.MassDelete, confirmed bool) []Note {
	if !md.Over {
		return nil
	}
	how := "--allow-mass-delete confirms them"
	switch {
	case confirmed:
		return []Note{warnNote(massTitle(md), md.Folders(4)), muted("confirmed in the review")}
	case f.allowMassDelete:
		return []Note{warnNote(massTitle(md), md.Folders(4)), muted(how)}
	case !f.yes && f.a.asks():
		how = "confirm them in the review, or with --allow-mass-delete"
	}
	ask := "is the base on the wrong branch or commit? "
	if f.cleaning() {
		ask = "does an ignore pattern match more than it should? "
	}
	return []Note{warnNote(massTitle(md), md.Folders(4)), muted(ask + how)}
}

// massTitle is "63 deletes: 31 % of the 200 files, unusually many".
func massTitle(md deploy.MassDelete) string {
	s := fmt.Sprintf("%d %s", md.Count, plural(md.Count, "delete"))
	if md.Total > 0 {
		s += fmt.Sprintf(": %d %% of the %d files", md.Percent, md.Total)
	}
	return s + ", unusually many"
}

func massReport(md deploy.MassDelete, allowed bool) *MassDeleteReport {
	return &MassDeleteReport{Count: md.Count, Total: md.Total, Percent: md.Percent, Folders: md.Folders(4), Allowed: allowed}
}

// massRefused explains a run the gate refused for its deletes (exit 2).
func (f *flow) massRefused(e *deploy.MassDeleteError) error {
	md := e.MassDelete
	f.rep.MassDelete = massReport(md, false)
	f.rep.Result = "error"
	f.rep.Error = e.Error()
	why := "Unusually many deletes often mean a base on the wrong branch or commit."
	if f.cleaning() {
		why = "Unusually many deletes often mean an ignore pattern that matches more than it should."
	}
	f.a.emit(Fail{Text: fmt.Sprintf("refusing to delete %s without an extra confirmation.", md.Describe()),
		Lines: []string{"Deletes: " + md.Folders(4) + ".",
			why,
			"If they are meant, confirm them in the review, or re-run with --allow-mass-delete."}})
	return Silent(ExitUsage)
}
