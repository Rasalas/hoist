package app

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/rasalas/hoist/internal/deploy"
	"github.com/rasalas/hoist/internal/gitdiff"
	"github.com/rasalas/hoist/internal/private"
	"github.com/rasalas/hoist/internal/remote"
)

// The overlay (ADR 036): paths a push uploaded with content that is in no
// commit. The deploy marker records them; the next push uploads the tracked
// ones again from git and offers the others as deletes a person must select.

// recorded is the overlay the marker records, without paths found gone from the server.
func (pl *planned) recorded() deploy.Overlay {
	rec := deploy.Overlay(pl.marker.OverlayEntries())
	for _, p := range pl.overlayGone {
		delete(rec, p)
	}
	return rec
}

// addOverlay adds the recorded paths the plan does not already cover:
// tracked ones as uploads of the committed version (the working tree with
// -u), others as deletes. Explicit-path pushes add none.
func (pl *planned) addOverlay() error {
	pl.overlay, pl.fromCommit = nil, map[string]bool{}
	if pl.marker == nil || pl.repo == nil || pl.mode == modePaths || len(pl.marker.Overlay) == 0 {
		return nil
	}
	head := pl.head()
	if head == "" {
		return nil
	}
	inPlan := map[string]bool{}
	for _, it := range append(append([]deploy.Item{}, pl.plan.Uploads...), pl.plan.Deletes...) {
		inPlan[it.Rel] = true
	}
	for _, it := range pl.includes {
		inPlan[it.Rel] = true
	}
	blobs, err := pl.repo.OpenBlobs()
	if err != nil {
		return err
	}
	defer blobs.Close()
	m, live := pl.mapper, pl.sess.Target.LiveRoot()
	var rels []string
	for rel := range pl.marker.OverlayEntries() {
		rels = append(rels, rel)
	}
	sort.Strings(rels)
	var items []deploy.Item
	for _, rel := range rels {
		abs := filepath.Join(m.LocalDir, filepath.FromSlash(rel))
		if inPlan[rel] {
			continue
		}
		if m.Excluded(abs, false) || m.Included(abs) {
			pl.plan.Skipped = append(pl.plan.Skipped, deploy.Skip{Path: rel, Reason: "uploaded uncommitted; not deployed from git now"})
			continue
		}
		repoRel, err := filepath.Rel(pl.repo.Root, abs)
		if err != nil || strings.HasPrefix(repoRel, "..") {
			continue
		}
		data, tracked, err := blobs.Get(head, filepath.ToSlash(repoRel))
		if err != nil {
			return err
		}
		if !tracked {
			items = append(items, deploy.Item{Op: deploy.Delete, Kind: gitdiff.Deleted, Rel: rel, Remote: remote.Join(live, rel), Overlay: true})
			continue
		}
		it := deploy.Item{Op: deploy.Upload, Kind: gitdiff.Modified, Rel: rel, Local: abs, Remote: remote.Join(live, rel),
			Size: int64(len(data)), Risky: m.Risk(abs), Overlay: true}
		fi, err := os.Lstat(abs)
		regular := err == nil && fi.Mode().IsRegular()
		switch {
		case regular && pl.rf.Uncommitted:
			it.Size = fi.Size()
		case regular && fi.Size() == int64(len(data)) && sameContent(abs, data):
			pl.fromCommit[rel] = true
		default:
			if it.Local, err = pl.committedCopy(rel, data); err != nil {
				return err
			}
			pl.fromCommit[rel] = true
		}
		items = append(items, it)
	}
	if len(pl.paths) > 0 {
		var ups, dels []deploy.Item
		for _, it := range items {
			if it.Op == deploy.Upload {
				ups = append(ups, it)
			} else {
				dels = append(dels, it)
			}
		}
		kept, err := m.Restrict(deploy.Plan{Uploads: ups, Deletes: dels}, pl.localPaths())
		if err != nil {
			return err
		}
		items = append(kept.Uploads, kept.Deletes...)
	}
	pl.overlay = items
	// The overlay rows cover these; the note on uncommitted files left out does not count them.
	covered := map[string]bool{}
	for _, it := range items {
		if rel, err := filepath.Rel(pl.repo.Root, filepath.Join(m.LocalDir, filepath.FromSlash(it.Rel))); err == nil {
			covered[filepath.ToSlash(rel)] = true
		}
	}
	var dirty []string
	for _, d := range pl.dirty {
		if !covered[d] {
			dirty = append(dirty, d)
		}
	}
	pl.dirty = dirty
	return nil
}

func sameContent(file string, data []byte) bool {
	b, err := os.ReadFile(file)
	return err == nil && bytes.Equal(b, data)
}

// committedCopy writes the committed content of rel to a private temp folder,
// the upload's content source; close removes it.
func (pl *planned) committedCopy(rel string, data []byte) (string, error) {
	if pl.committedDir == "" {
		dir, err := private.MkdirTemp(pl.app.RT.TempDir, "hoist-committed-*")
		if err != nil {
			return "", err
		}
		pl.committedDir = dir
	}
	p := filepath.Join(pl.committedDir, filepath.FromSlash(rel))
	if err := private.MkdirAll(filepath.Dir(p)); err != nil {
		return "", err
	}
	return p, private.WriteFile(p, data)
}

// close removes the committed copies.
func (pl *planned) close() {
	if pl.committedDir != "" {
		_ = os.RemoveAll(pl.committedDir)
		pl.committedDir = ""
	}
}

// dropGone leaves out overlay deletes of files that are no longer on the
// server; the next marker no longer records them.
func (pl *planned) dropGone(ctx context.Context, c remote.Client) error {
	var kept []deploy.Item
	for _, it := range pl.overlay {
		if it.Op == deploy.Delete {
			_, err := c.Stat(ctx, it.Remote)
			if errors.Is(err, fs.ErrNotExist) {
				pl.overlayGone = append(pl.overlayGone, it.Rel)
				continue
			}
			if err != nil {
				return fmt.Errorf("check %s: %w", it.Remote, err)
			}
		}
		kept = append(kept, it)
	}
	pl.overlay = kept
	return nil
}

// overlayItems are the overlay's uploads or deletes.
func (pl *planned) overlayItems(op deploy.Op) []deploy.Item {
	var out []deploy.Item
	for _, it := range pl.overlay {
		if it.Op == op {
			out = append(out, it)
		}
	}
	return out
}

// markDirty finds the candidate uploads whose content is in no commit: not
// tracked at HEAD, or different from it. Include files have their own
// manifest (ADR 029) and committed copies are clean by construction.
func (pl *planned) markDirty(items []deploy.Item) error {
	pl.dirtyUploads = deploy.Overlay{}
	if pl.repo == nil {
		return nil
	}
	head := pl.head()
	if head == "" {
		return nil
	}
	tree, err := pl.repo.Tree(head)
	if err != nil {
		return err
	}
	tracked := map[string]bool{}
	for _, f := range tree {
		tracked[f.Path] = true
	}
	dirty, err := pl.repo.Dirty()
	if err != nil {
		return err
	}
	changed := map[string]bool{}
	for _, d := range dirty {
		changed[d] = true
	}
	var blobs *gitdiff.Blobs
	defer func() {
		if blobs != nil {
			blobs.Close()
		}
	}()
	for _, it := range items {
		abs := filepath.Join(pl.mapper.LocalDir, filepath.FromSlash(it.Rel))
		if it.Op != deploy.Upload || it.Include || it.Local != abs {
			continue
		}
		rel, err := filepath.Rel(pl.repo.Root, abs)
		if err != nil || strings.HasPrefix(rel, "..") {
			continue
		}
		rel = filepath.ToSlash(rel)
		if tracked[rel] && !changed[rel] {
			continue
		}
		if tracked[rel] {
			if blobs == nil {
				if blobs, err = pl.repo.OpenBlobs(); err != nil {
					return err
				}
			}
			data, ok, err := blobs.Get(head, rel)
			if err != nil {
				return err
			}
			if ok && sameContent(abs, data) {
				continue
			}
		}
		e, err := deploy.FileSum(abs)
		if err != nil {
			return err
		}
		pl.dirtyUploads[it.Rel] = e
	}
	return nil
}

// overlayMarker is the previous marker with a new overlay: runs that do not
// deploy the whole range keep its commit.
func (pl *planned) overlayMarker(next deploy.Overlay) []byte {
	m := *pl.marker
	legacy := m.Uncommitted && len(m.Overlay) == 0 // recorded before hoist listed the paths
	m.SetOverlay(next)
	m.Uncommitted = m.Uncommitted || legacy
	return m.Encode()
}

// pushMarker decides the deploy marker of a push: HEAD with the new
// overlay after a complete run, otherwise the previous marker with the new
// overlay when that changed.
func (pl *planned) pushMarker(in deploy.MarkerInput) []byte {
	var prev deploy.Overlay
	if pl.marker != nil {
		prev = deploy.Overlay(pl.marker.OverlayEntries())
	}
	next := pl.recorded().Next(in, pl.dirtyUploads)
	touched := len(in.Uploads)+len(in.Deletes) > 0
	// Risky files left out do not make the deploy partial (ADR 033).
	if touched && pl.complete(fromGit(in.Uploads)+fromGit(in.Identical)+fromGit(in.LeftOut)) {
		m, _ := pl.newMarker(in.BackupID, next)
		return m
	}
	if pl.marker != nil && !next.Equal(prev) {
		return pl.overlayMarker(next)
	}
	return nil
}

// overlayNotes explain the overlay rows. asked is true when a person reviews
// this run; offline describes what the next push will do.
func (pl *planned) overlayNotes(asked, offline bool) []Note {
	var notes []Note
	committed, again := 0, 0
	for _, it := range pl.overlayItems(deploy.Upload) {
		if pl.fromCommit[it.Rel] {
			committed++
		} else {
			again++
		}
	}
	if committed > 0 {
		notes = append(notes, infoNote(fmt.Sprintf("%d %s uploaded uncommitted before: the committed version goes back", committed, plural(committed, "file was", "files were"))))
	}
	if again > 0 {
		notes = append(notes, muted(fmt.Sprintf("%d %s uploaded uncommitted before: the working-tree version is uploaded again", again, plural(again, "file was", "files were"))))
	}
	if n := len(pl.overlayItems(deploy.Delete)); n > 0 {
		what := fmt.Sprintf("%d %s uploaded uncommitted and %s not in git", n, plural(n, "file was", "files were"), plural(n, "is", "are"))
		switch {
		case offline:
			notes = append(notes, warnNote(what+": the next push offers to delete "+plural(n, "it", "them")+", deselected"))
		case asked:
			notes = append(notes, warnNote(what+": deleted only if selected; left unselected, "+plural(n, "it stays", "they stay")+" on the server and "+plural(n, "is", "are")+" no longer offered"))
		default:
			notes = append(notes, warnNote(what+": "+plural(n, "it stays", "they stay")+" on the server and "+plural(n, "is", "are")+" offered again until a person reviews a push"))
		}
	}
	return notes
}

// overlaySummary is "2 uncommitted files: a.php, b.php" for the target card.
func overlaySummary(paths []string) string {
	n := len(paths)
	shown := paths
	if n > 3 {
		shown = paths[:3]
	}
	s := fmt.Sprintf("%d uncommitted %s: %s", n, plural(n, "file"), strings.Join(shown, ", "))
	if n > 3 {
		s += fmt.Sprintf(" and %d more", n-3)
	}
	return s
}
