package deploy

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"sort"
	"strings"
	"time"

	"github.com/rasalas/hoist/internal/meta"
	"github.com/rasalas/hoist/internal/remote"
)

// ServerChange is a file that changed on the server after the inspection.
type ServerChange struct {
	Rel  string
	What string // e.g. "changed on the server", "deleted on the server"
}

// ChangedError stops a run before the swap: files it would overwrite or
// delete changed since the inspection (ADR 046). Nothing went live (exit 3).
type ChangedError struct{ Changes []ServerChange }

func (e *ChangedError) Error() string {
	var names []string
	for i, c := range e.Changes {
		if i == 3 {
			names = append(names, fmt.Sprintf("and %d more", len(e.Changes)-3))
			break
		}
		names = append(names, c.Rel)
	}
	n := len(e.Changes)
	return fmt.Sprintf("%d %s changed on the server since the check: %s", n, map[bool]string{true: "file", false: "files"}[n == 1], strings.Join(names, ", "))
}

// Recheck is what the check before the swap cost.
type Recheck struct {
	Folders int // listings
	Timed   int // files proven unchanged by their exact time (MLST or MDTM)
	Hashed  int // files downloaded because neither listing nor exact time proved them unchanged
	Took    time.Duration
}

// recheck compares every file the run overwrites or deletes with what the
// inspection saw: one listing per folder, and a download only where size
// and time cannot prove the file unchanged.
func (r *runner) recheck() (*ChangedError, error) {
	in := r.job.Inspection
	items := r.job.Items()
	if in == nil || in.listed == nil || len(items) == 0 {
		return nil, nil
	}
	start := time.Now()
	r.emit(StageRecheck, -1, Running, 0, nil, 0)
	stats := &Recheck{}
	defer func() { stats.Took = time.Since(start); r.rechecked = stats }()

	now := map[string]map[string]remote.Entry{}
	for _, it := range items {
		d := path.Dir(it.Remote)
		if _, ok := now[d]; ok {
			continue
		}
		es, err := r.c.List(r.ctx, d)
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return nil, fmt.Errorf("re-check %s: %w", d, err)
		}
		stats.Folders++
		now[d] = byName(es)
	}
	offset, known := r.clockOffset(now)
	ex := &exactClock{r: r}
	var changes []ServerChange
	for _, it := range items {
		st, ok := in.State(it.Remote)
		if !ok {
			continue
		}
		d, name := path.Dir(it.Remote), path.Base(it.Remote)
		cur, exists := now[d][name]
		if !exists && st.Exists {
			cur, exists = lookup(now[d], name)
		}
		exists = exists && !cur.IsDir
		switch {
		case !st.Exists && exists:
			changes = append(changes, ServerChange{it.Rel, "created on the server"})
			continue
		case !st.Exists:
			continue
		case !exists:
			changes = append(changes, ServerChange{it.Rel, "deleted on the server"})
			continue
		case cur.Size != st.Size:
			changes = append(changes, ServerChange{it.Rel, "changed on the server"})
			continue
		}
		if old, ok := lookup(byName(in.listed[d]), name); ok && !old.ModTime.IsZero() && old.ModTime.Equal(cur.ModTime) && old.Size == cur.Size &&
			known && old.ModTime.Before(in.listedAt[d].Add(offset).Add(-time.Minute).Truncate(time.Minute)) {
			continue // listed alike, and old enough that a later write would show another time
		}
		if ex.before(it.Remote, in.listedAt[d]) {
			stats.Timed++
			continue
		}
		stats.Hashed++
		same, err := r.sameAsInspected(it.Remote, st)
		if err != nil {
			return nil, fmt.Errorf("re-check %s: %w", it.Rel, err)
		}
		if !same {
			changes = append(changes, ServerChange{it.Rel, "changed on the server"})
		}
	}
	r.emit(StageRecheck, -1, Done, 0, nil, 0)
	if len(changes) == 0 {
		return nil, nil
	}
	sort.Slice(changes, func(i, j int) bool { return changes[i].Rel < changes[j].Rel })
	return &ChangedError{Changes: changes}, nil
}

// lookup finds name in a listing; a server that folds case may list it in another case.
func lookup(es map[string]remote.Entry, name string) (remote.Entry, bool) {
	if e, ok := es[name]; ok {
		return e, true
	}
	for n, e := range es {
		if strings.EqualFold(n, name) {
			return e, true
		}
	}
	return remote.Entry{}, false
}

func byName(es []remote.Entry) map[string]remote.Entry {
	out := make(map[string]remote.Entry, len(es))
	for _, e := range es {
		out[e.Name] = e
	}
	return out
}

// clockOffset translates the local clock into the times the server lists,
// from the temp files phase 1 wrote: listings may be in the server's time
// zone and have minute precision. The smallest offset is the safe one.
func (r *runner) clockOffset(now map[string]map[string]remote.Entry) (time.Duration, bool) {
	var off time.Duration
	known := false
	for i, tmp := range r.temps {
		if tmp == "" || i >= len(r.stagedAt) || r.stagedAt[i].IsZero() {
			continue
		}
		e, ok := now[path.Dir(tmp)][path.Base(tmp)]
		if !ok || e.ModTime.IsZero() {
			continue
		}
		if d := e.ModTime.Sub(r.stagedAt[i]); !known || d < off {
			off, known = d, true
		}
	}
	return off, known
}

// exactClock compares exact server times (MLST, MDTM) with the local clock,
// offset by the temp files phase 1 wrote.
type exactClock struct {
	r      *runner
	asked  bool
	known  bool
	offset time.Duration
}

// before reports whether p was last written before local time t: then it
// still holds what the inspection read after t.
func (x *exactClock) before(p string, t time.Time) bool {
	if !x.asked {
		x.asked = true
		x.offset, x.known = x.measure()
	}
	if !x.known || t.IsZero() {
		return false
	}
	mt, err := remote.ModTime(x.r.ctx, x.r.c, p)
	// Exact times are whole seconds: a write in the second of t may show the second before.
	return err == nil && !mt.IsZero() && !mt.Add(time.Second).After(t.Add(x.offset))
}

// measure is the smallest difference between a temp file's exact time and
// when its upload finished; up to three temp files are asked.
func (x *exactClock) measure() (time.Duration, bool) {
	r := x.r
	var off time.Duration
	known, asked := false, 0
	for i, tmp := range r.temps {
		if tmp == "" || i >= len(r.stagedAt) || r.stagedAt[i].IsZero() {
			continue
		}
		mt, err := remote.ModTime(r.ctx, r.c, tmp)
		if errors.Is(err, remote.ErrNoModTime) {
			return 0, false
		}
		if err == nil && !mt.IsZero() {
			if d := mt.Sub(r.stagedAt[i]); !known || d < off {
				off, known = d, true
			}
		}
		if asked++; asked == 3 {
			break
		}
	}
	return off, known
}

// sameAsInspected downloads a server file and compares it with the inspection.
func (r *runner) sameAsInspected(remotePath string, st State) (bool, error) {
	h := sha256.New()
	n := &countWriter{w: h}
	if err := r.c.Download(r.ctx, remotePath, n, st.Size+1); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return false, nil
		}
		return false, err
	}
	return n.n == st.Size && bytes.Equal(h.Sum(nil), st.Sum[:]), nil
}

// recheck runs the checksums of the live release again right before the
// switch and reads current again (ADR 046).
func (r *releaseRun) recheck() error {
	r.step(StageRecheck, Running, "", nil)
	start := time.Now()
	stats := &Recheck{}
	defer func() { stats.Took = time.Since(start); r.out.Recheck = stats }()
	cur, err := readCurrent(r.ctx, r.sc, r.root)
	if err != nil {
		return fmt.Errorf("re-check current: %w", err)
	}
	if cur != r.rs.Current {
		what := "now points at release " + cur
		if cur == "" {
			what = "no longer points at a release"
		}
		return &ChangedError{Changes: []ServerChange{{meta.CurrentLink, what}}}
	}
	if cur == "" || len(r.rs.Sums) == 0 || r.rs.Tools.Sum == "" {
		r.step(StageRecheck, Done, "", nil)
		return nil
	}
	var out bytes.Buffer
	dir := meta.ReleasePath(r.root, cur)
	if _, err := r.sc.Exec(r.ctx, r.rs.Tools.Sum+" -c --quiet", remote.ExecOptions{Dir: dir, Stdin: bytes.NewReader(meta.FormatSums(r.rs.Sums)), Stdout: &out}); err != nil {
		return fmt.Errorf("re-check release %s: %w", cur, err)
	}
	failed := failedSums(&out)
	wasHot := map[string]bool{}
	for _, p := range r.rs.Hot {
		wasHot[p] = true
	}
	var changes []ServerChange
	for rel, missing := range failed {
		if _, ok := r.rs.Sums[rel]; !ok {
			continue
		}
		switch {
		case !wasHot[rel]:
			changes = append(changes, ServerChange{rel, "changed on the server"})
		case missing:
			if _, had := r.rs.hotSums[rel]; had {
				changes = append(changes, ServerChange{rel, "deleted on the server"})
			}
		default:
			// Edited before the inspection too: the inspection kept its checksum.
			stats.Hashed++
			h := sha256.New()
			err := r.sc.Download(r.ctx, remote.Join(dir, rel), h, 0)
			if err != nil && !errors.Is(err, fs.ErrNotExist) {
				return fmt.Errorf("re-check %s: %w", rel, err)
			}
			if err != nil || hexSum([32]byte(h.Sum(nil))) != r.rs.hotSums[rel] {
				changes = append(changes, ServerChange{rel, "changed on the server"})
			}
		}
	}
	for rel := range wasHot {
		if _, still := failed[rel]; !still {
			changes = append(changes, ServerChange{rel, "changed on the server"})
		}
	}
	if len(changes) > 0 {
		sort.Slice(changes, func(i, j int) bool { return changes[i].Rel < changes[j].Rel })
		return &ChangedError{Changes: changes}
	}
	r.step(StageRecheck, Done, "", nil)
	return nil
}
