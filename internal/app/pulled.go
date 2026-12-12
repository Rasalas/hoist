package app

import (
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/rasalas/hoist/internal/config"
	"github.com/rasalas/hoist/internal/conflict"
	"github.com/rasalas/hoist/internal/deploy"
	"github.com/rasalas/hoist/internal/gitdiff"
	"github.com/rasalas/hoist/internal/private"
)

// The pulled record (ADR 045): per target and path, the server content hoist
// pull merged into the working tree. The next push expects that content on
// the server instead of the base commit's; the next pull merges against a
// copy of it kept in .hoist/pulls/server/.

// PulledFile is one recorded path.
type PulledFile struct {
	SHA256   string    `json:"sha256"`
	Size     int64     `json:"size"`
	PulledAt time.Time `json:"pulled_at"`
	Base     string    `json:"base,omitempty"` // the commit merged against, "" without one
	// After a conflict: the sha256 of the file with the markers pull wrote,
	// and the local file from before that (relative to the project), which
	// --ours puts back (ADR 058).
	Marked string `json:"marked,omitempty"`
	Ours   string `json:"ours,omitempty"`
	// Kept: --ours kept the local version, which replaces the server's change.
	Kept bool `json:"kept,omitempty"`
}

type pulledDoc struct {
	Schema  int                              `json:"schema"`
	Targets map[string]map[string]PulledFile `json:"targets"`
}

// PulledStore is .hoist/pulls/: pulled.json and the local backups of pull.
type PulledStore struct{ Dir string }

func (a *App) pulls(root string) PulledStore {
	return PulledStore{Dir: filepath.Join(root, config.PullsDir)}
}

func (s PulledStore) file() string { return filepath.Join(s.Dir, "pulled.json") }

func (s PulledStore) read() (pulledDoc, error) {
	d := pulledDoc{Schema: 1, Targets: map[string]map[string]PulledFile{}}
	b, err := os.ReadFile(s.file())
	if errors.Is(err, fs.ErrNotExist) {
		return d, nil
	}
	if err != nil {
		return d, err
	}
	if err := json.Unmarshal(b, &d); err != nil {
		return d, err
	}
	if d.Targets == nil {
		d.Targets = map[string]map[string]PulledFile{}
	}
	return d, nil
}

// Load returns the recorded paths of target (empty without a record).
func (s PulledStore) Load(target string) (map[string]PulledFile, error) {
	d, err := s.read()
	return maps.Clone(d.Targets[target]), err
}

// Update changes the record of target with fn and writes it back.
func (s PulledStore) Update(target string, fn func(rec map[string]PulledFile)) error {
	d, err := s.read()
	if err != nil {
		return err
	}
	rec := d.Targets[target]
	if rec == nil {
		rec = map[string]PulledFile{}
	}
	before := maps.Clone(rec)
	fn(rec)
	if maps.Equal(before, rec) {
		return nil
	}
	if len(rec) == 0 {
		delete(d.Targets, target)
	} else {
		d.Targets[target] = rec
	}
	if err := s.ensure(); err != nil {
		return err
	}
	b, err := json.MarshalIndent(d, "", "  ")
	if err != nil {
		return err
	}
	tmp := s.file() + ".tmp"
	if err := private.WriteFile(tmp, append(b, '\n')); err != nil {
		return err
	}
	if err := os.Rename(tmp, s.file()); err != nil {
		return err
	}
	s.dropCopies(d)
	return nil
}

// copyPath is where the server content with sha256 sum is kept: the base of
// the next pull of a recorded path.
func (s PulledStore) copyPath(sum string) string { return filepath.Join(s.Dir, "server", sum) }

// SaveCopy keeps server content a pull merged (owner-only, like the backups).
func (s PulledStore) SaveCopy(data []byte) error {
	if err := s.ensure(); err != nil {
		return err
	}
	p := s.copyPath(deploy.SumBytes(data))
	if _, err := os.Stat(p); err == nil {
		return nil
	}
	if err := private.MkdirAll(filepath.Dir(p)); err != nil {
		return err
	}
	tmp := p + ".tmp"
	if err := private.WriteFile(tmp, data); err != nil {
		return err
	}
	return os.Rename(tmp, p)
}

// Copy returns the kept server content with sum, if it is still there and intact.
func (s PulledStore) Copy(sum string) ([]byte, bool) {
	b, err := os.ReadFile(s.copyPath(sum))
	if err != nil || deploy.SumBytes(b) != sum {
		return nil, false
	}
	return b, true
}

// dropCopies removes the kept server copies no record entry names.
func (s PulledStore) dropCopies(d pulledDoc) {
	es, err := os.ReadDir(filepath.Join(s.Dir, "server"))
	if err != nil {
		return
	}
	keep := map[string]bool{}
	for _, rec := range d.Targets {
		for _, f := range rec {
			keep[f.SHA256] = true
		}
	}
	for _, e := range es {
		if !keep[e.Name()] {
			_ = os.Remove(filepath.Join(s.Dir, "server", e.Name()))
		}
	}
}

// ensure creates the owner-only folder with a .gitignore that hides it from git.
func (s PulledStore) ensure() error {
	if err := private.Root(s.Dir); err != nil {
		return err
	}
	ignore := filepath.Join(s.Dir, ".gitignore")
	if _, err := os.Stat(ignore); errors.Is(err, fs.ErrNotExist) {
		return private.WriteFile(ignore, []byte("*\n"))
	}
	return nil
}

// Sums are the recorded server hashes by path, for the drift check.
func pulledSums(rec map[string]PulledFile) map[string]string {
	out := map[string]string{}
	for p, f := range rec {
		out[p] = f.SHA256
	}
	return out
}

// keptPaths are the recorded paths whose local version --ours kept.
func keptPaths(rec map[string]PulledFile) map[string]bool {
	out := map[string]bool{}
	for p, f := range rec {
		if f.Kept {
			out[p] = true
		}
	}
	return out
}

// loadPulled reads the pulled record of the plan's target.
func (pl *planned) loadPulled() error {
	rec, err := pl.app.pulls(pl.sess.Project.Root).Load(pl.sess.Target.Name)
	if err != nil {
		return fmt.Errorf("read the pulled record (%s): %w", config.PullsDir, err)
	}
	pl.pulled = rec
	return nil
}

// addPulled puts the recorded paths the plan lacks into it, uploaded from
// the working tree; a path deleted locally becomes a delete candidate.
func (pl *planned) addPulled() {
	if len(pl.pulled) == 0 || pl.mode == modePaths {
		return
	}
	inPlan := map[string]bool{}
	for _, it := range append(append(append([]deploy.Item{}, pl.plan.Uploads...), pl.plan.Deletes...), pl.includes...) {
		inPlan[it.Rel] = true
	}
	m := pl.mapper
	var ups, dels []deploy.Item
	for _, rel := range slices.Sorted(maps.Keys(pl.pulled)) {
		abs := filepath.Join(m.LocalDir, filepath.FromSlash(rel))
		it, ok := m.PathItem(abs)
		if inPlan[rel] || !ok || m.Included(abs) {
			continue
		}
		it.Pulled = true
		fi, err := os.Lstat(abs)
		switch {
		case err == nil && fi.Mode().IsRegular():
			it.Size = fi.Size()
			ups = append(ups, it)
		case errors.Is(err, fs.ErrNotExist):
			it.Op, it.Kind, it.Local, it.Risky = deploy.Delete, gitdiff.Deleted, "", ""
			dels = append(dels, it)
		}
	}
	if len(pl.paths) > 0 {
		kept, err := m.Restrict(deploy.Plan{Uploads: ups, Deletes: dels}, pl.localPaths())
		if err != nil {
			return
		}
		ups, dels = kept.Uploads, kept.Deletes
	}
	pl.plan.Uploads = append(pl.plan.Uploads, ups...)
	pl.plan.Deletes = append(pl.plan.Deletes, dels...)
}

// settlePulled drops the recorded paths a run replaced on the server and
// those whose server copy no longer holds the recorded content.
func (a *App) settlePulled(pl *planned, o *op, results []deploy.Result) {
	if o.prep == nil {
		return
	}
	store := a.pulls(pl.sess.Project.Root)
	rec, err := store.Load(pl.sess.Target.Name) // p in the review may have added to it
	if err != nil || len(rec) == 0 {
		return
	}
	done := map[string]bool{}
	for _, r := range results {
		if r.Status == deploy.Done {
			done[r.Item.Rel] = true
		}
	}
	items := append(append([]deploy.Item{}, o.uploads()...), o.deletes()...)
	items = append(items, o.identical()...)
	stale := map[string]bool{}
	for _, it := range items {
		st := o.state(it)
		if e, ok := rec[it.Rel]; ok && st.Item.Rel != "" && !st.Pulled && (!st.Exists || hex.EncodeToString(st.Sum[:]) != e.SHA256) {
			stale[it.Rel] = true
		}
	}
	for p := range stale {
		if pl.unresolved(p, rec[p]) > 0 {
			delete(stale, p) // hoist pull --ours still needs the entry
		}
	}
	if len(done)+len(stale) == 0 {
		return
	}
	err = store.Update(pl.sess.Target.Name, func(rec map[string]PulledFile) {
		for p := range rec {
			if done[p] || stale[p] {
				delete(rec, p)
			}
		}
	})
	if err != nil {
		a.emit(Warn{Text: "could not update the pulled record: " + err.Error()})
	}
}

// unresolved is the line of the conflict markers an earlier pull left in the
// working-tree file of rel, 0 once they are gone.
func (pl *planned) unresolved(rel string, f PulledFile) int {
	if f.Marked == "" || pl.mapper.ConflictsAllowed(rel) {
		return 0
	}
	line, _ := conflict.File(filepath.Join(pl.mapper.LocalDir, filepath.FromSlash(rel)))
	return line
}

// pulledOnly keeps the repository paths the pulled record names.
func (pl *planned) pulledOnly(dirty []string) []string {
	var out []string
	for _, d := range dirty {
		rel, err := filepath.Rel(pl.mapper.LocalDir, filepath.Join(pl.repo.Root, filepath.FromSlash(d)))
		if _, ok := pl.pulled[filepath.ToSlash(rel)]; err == nil && ok {
			out = append(out, d)
		}
	}
	return out
}

// clearPulled empties the target's record once a release replaced every file.
func (a *App) clearPulled(pl *planned) {
	if len(pl.pulled) == 0 {
		return
	}
	err := a.pulls(pl.sess.Project.Root).Update(pl.sess.Target.Name, func(rec map[string]PulledFile) { clear(rec) })
	if err != nil {
		a.emit(Warn{Text: "could not update the pulled record: " + err.Error()})
	}
}
