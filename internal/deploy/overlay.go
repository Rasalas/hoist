package deploy

import (
	"maps"

	"github.com/rasalas/hoist/internal/meta"
)

// Overlay is the set of paths whose server content is in no commit, as the
// deploy marker records it (ADR 036), keyed by path below the remote root.
type Overlay map[string]meta.OverlayFile

// Next is the overlay after a run. dirty holds the run's candidate uploads
// whose content is uncommitted. Uploaded or identical paths are recorded
// when dirty and dropped otherwise, deleted paths are dropped, and so are
// overlay deletes a person left unselected. Paths the run did not touch keep
// their entry.
func (o Overlay) Next(in MarkerInput, dirty Overlay) Overlay {
	next := maps.Clone(o)
	if next == nil {
		next = Overlay{}
	}
	for _, it := range append(append([]Item{}, in.Uploads...), in.Identical...) {
		if e, ok := dirty[it.Rel]; ok {
			next[it.Rel] = e
		} else {
			delete(next, it.Rel)
		}
	}
	for _, it := range in.Deletes {
		delete(next, it.Rel)
	}
	if in.Confirm == ConfirmInteractive {
		for _, it := range in.PlannedDeletes {
			if it.Overlay {
				delete(next, it.Rel) // deleted above, or left on the server on purpose
			}
		}
	}
	return next
}

// Equal reports whether both record the same paths and content.
func (o Overlay) Equal(p Overlay) bool { return maps.Equal(o, p) }

// ExpectOverlay is what hoist uploaded to an overlay path; without a
// recorded file the path is not drift-checked.
func ExpectOverlay(e meta.OverlayFile) Expect {
	if e.SHA256 == "" {
		return Expect{}
	}
	x := ExpectRecorded(meta.IncludeEntry{SHA256: e.SHA256, Size: e.Size})
	x.Since = "hoist uploaded it uncommitted"
	return x
}

// FileSum hashes a local file for the overlay.
func FileSum(local string) (meta.OverlayFile, error) {
	size, sum, err := hashFile(local)
	if err != nil {
		return meta.OverlayFile{}, err
	}
	return meta.OverlayFile{SHA256: hexSum(sum), Size: size}, nil
}
