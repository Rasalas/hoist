package app

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"

	"github.com/rasalas/hoist/internal/config"
	"github.com/rasalas/hoist/internal/conflict"
	"github.com/rasalas/hoist/internal/deploy"
	"github.com/rasalas/hoist/internal/eol"
	"github.com/rasalas/hoist/internal/gitdiff"
	"github.com/rasalas/hoist/internal/meta"
	"github.com/rasalas/hoist/internal/private"
	"github.com/rasalas/hoist/internal/remote"
)

// PullOptions are the flags of hoist pull.
type PullOptions struct {
	Paths     []string
	Theirs    bool // take the server's version
	Ours      bool // keep the local version
	TrustHost bool
}

// PullReport is the result of hoist pull.
type PullReport struct {
	Target   *config.Target
	Base     string // the commit merged against, "" without one
	Result   string // pulled, conflict, nothing, error
	ExitCode int
	Files    []PullFile
	// LineEndings are files pull without paths left alone: their server copy
	// differs from the base only in line endings (ADR 054).
	LineEndings []string
	Backup      string // folder with the previous local files, relative to the project
	Error       string
}

// What pull did to a path (PullFile.Status).
const (
	PullMerged      = "merged"      // the server's change merged cleanly into the local file
	PullConflict    = "conflict"    // conflict markers written, or a change against a local delete
	PullUnmergeable = "unmergeable" // binary or minified: nothing written without --theirs or --ours
	PullTheirs      = "theirs"      // --theirs: the server's version written
	PullOurs        = "ours"        // --ours: the local version kept
	PullAdded       = "added"       // only on the server: written locally
	PullSame        = "same"        // the local file already has the server's content
	PullDone        = "pulled"      // an earlier pull merged this server content
	PullUnchanged   = "unchanged"   // the server has the base's content
	PullMissing     = "missing"     // not on the server
)

// PullFile is what pull did to one path.
type PullFile struct {
	Path      string
	Status    string
	Conflicts int
	Reason    string // why a file was not merged
	Server    string // sha256 of the server copy, "" when missing
	Backup    string // the previous local file, relative to the project
	// LineEndings: the server copy of a same or unchanged file has other line endings.
	LineEndings bool
	// Line is where the conflict markers of an earlier pull or merge start.
	Line int
	// Edited: --theirs or --ours replaced a conflicted file that was edited
	// after the conflict; Backup has that version.
	Edited bool
}

// Unresolved reports whether the file still needs a person.
func (f PullFile) Unresolved() bool { return f.Status == PullConflict || f.Status == PullUnmergeable }

// Pull merges changes made on the server into the working tree (hoist pull, ADR 045).
func (a *App) Pull(ctx context.Context, o PullOptions) error {
	if o.Theirs && o.Ours {
		return Usagef("--theirs and --ours contradict each other")
	}
	s, err := a.LoadSession()
	if err != nil {
		return err
	}
	pl, err := a.plannedFor(s, Range{}, o.Paths)
	if err != nil {
		return err
	}
	defer pl.close()
	t := s.Target
	rep := &PullReport{Target: t}
	fail := func(err error) error {
		rep.Result, rep.Error, rep.ExitCode = "error", err.Error(), ExitCode(err)
		a.emit(Report{Doc: rep})
		return err
	}
	if pl.repo == nil {
		return fail(Usagef("not a git repository: hoist pull merges into the git working tree"))
	}
	a.header("pull", s)
	defer a.emit(Idle{})
	c, err := a.connect(ctx, t, o.TrustHost)
	if err != nil {
		return fail(Failure(err))
	}
	defer c.Close()
	a.emit(Busy{Text: "Reading the deploy marker"})
	if err := pl.readMarker(ctx, c); err != nil {
		return fail(Failure(err))
	}
	status := markerNotes(pl.marker, pl.markerRead)
	if t.IsReleases() {
		live, err := needLive(ctx, c, t, "pull")
		if err != nil {
			a.emit(Idle{})
			return fail(err)
		}
		pl.live = live
		status = liveNotes(pl.marker, live)
	}
	a.emit(Idle{})
	a.targetCard(s, append(c.status(), status...))
	pu, err := a.newPuller(pl, o.Theirs, o.Ours)
	if err != nil {
		return fail(err)
	}
	defer pu.close()
	rep.Base = pu.base

	var items []deploy.Item
	if len(o.Paths) == 0 {
		var missing []string
		if items, missing, err = a.drifted(ctx, c, pl, pu, rep); err != nil {
			return fail(err)
		}
		for _, rel := range missing {
			rep.Files = append(rep.Files, PullFile{Path: rel, Status: PullMissing})
		}
		items = pu.withUnresolved(items, missing)
	} else if items, err = pu.named(o.Paths); err != nil {
		return fail(err)
	}
	for i, it := range items {
		a.emit(Busy{Text: "Pulling", Done: i + 1, Total: len(items), Detail: []string{it.Rel}})
		theirs, err := readServer(ctx, c, it.Remote)
		if errors.Is(err, fs.ErrNotExist) {
			rep.Files = append(rep.Files, PullFile{Path: it.Rel, Status: PullMissing})
			continue
		}
		if err != nil {
			return fail(Failure(fmt.Errorf("download %s: %w", it.Rel, err)))
		}
		f, _, err := pu.one(it, theirs)
		if err != nil {
			pu.save()
			return fail(Failure(err))
		}
		rep.Files = append(rep.Files, f)
	}
	a.emit(Idle{})
	if err := pu.save(); err != nil {
		return fail(Failure(fmt.Errorf("record the pulled files: %w", err)))
	}
	sort.Slice(rep.Files, func(i, j int) bool { return rep.Files[i].Path < rep.Files[j].Path })
	rep.Backup = pu.relBackup()
	rep.Result, rep.ExitCode = "nothing", ExitOK
	for _, f := range rep.Files {
		switch {
		case f.Unresolved():
			rep.Result, rep.ExitCode = "conflict", ExitDrift
		case rep.Result == "nothing" && pu.changed[f.Path]:
			rep.Result = "pulled"
		}
	}
	a.emit(pullMessage(pu, rep))
	a.emit(Report{Doc: rep})
	if rep.ExitCode != ExitOK {
		return Silent(rep.ExitCode)
	}
	return nil
}

func readServer(ctx context.Context, c remote.Client, p string) ([]byte, error) {
	var b bytes.Buffer
	if err := c.Download(ctx, p, &b, 0); err != nil {
		return nil, err
	}
	return b.Bytes(), nil
}

// drifted lists the tracked files whose server copy differs from the base
// commit, compared the way verify compares; missing are files the server no
// longer has. Files with other line endings go to rep.
func (a *App) drifted(ctx context.Context, c remote.Client, pl *planned, pu *puller, rep *PullReport) (items []deploy.Item, missing []string, err error) {
	t := pl.sess.Target
	if pu.base == "" {
		what := "no deploy marker on " + t.Name
		if pl.marker != nil {
			what = "the deploy marker names commit " + gitdiff.Short(pl.marker.Commit) + ", which is not in this repository"
		}
		return nil, nil, Usagef("%s, so there is no base to find server changes against; pass the paths to pull", what)
	}
	tree, err := pl.repo.Tree(pu.base)
	if err != nil {
		return nil, nil, Failure(err)
	}
	m := pl.mapper
	byRemote := map[string]deploy.Item{}
	var wants []deploy.Want
	for _, tf := range tree {
		abs := filepath.Join(pl.repo.Root, filepath.FromSlash(tf.Path))
		it, ok := m.PathItem(abs)
		// Include files are build output; pull leaves them to an explicit path.
		if !ok || m.Included(abs) || (t.IsReleases() && inShared(t.Shared, it.Rel)) {
			continue
		}
		data, ok, err := pu.blobs.Get(pu.base, tf.Path)
		if err != nil || !ok {
			return nil, nil, Failure(fmt.Errorf("read %s at %s: %v", tf.Path, gitdiff.Short(pu.base), err))
		}
		byRemote[it.Remote] = it
		wants = append(wants, deploy.Want{Rel: it.Rel, Remote: it.Remote, Size: int64(len(data)), Content: func() ([]byte, error) { return data, nil }})
	}
	checks, summed, err := a.releaseSums(ctx, c, pl, wants, false, nil)
	if !summed && err == nil {
		checks, err = deploy.Verify(ctx, c, wants, deploy.VerifyOptions{Jobs: DefaultJobs, Dial: a.moreConns(c),
			Warn:     func(m string) { a.emit(Info{Text: m, Now: true}) },
			Progress: func(done, total int) { a.emit(Busy{Text: "Comparing with the server", Done: done, Total: total}) }})
	}
	a.emit(Idle{})
	if err != nil {
		return nil, nil, Failure(err)
	}
	rec := pl.marker.OverlayEntries()
	for _, ch := range checks {
		switch ch.Status {
		case deploy.VerifyMissing:
			missing = append(missing, ch.Rel)
		case deploy.VerifyLineEndings:
			rep.LineEndings = append(rep.LineEndings, ch.Rel)
		case deploy.VerifyDiffers:
			if ok, err := recordedOverlay(ctx, c, rec, &ch); err != nil {
				return nil, nil, Failure(err)
			} else if !ok {
				items = append(items, byRemote[ch.Remote])
			}
		}
	}
	return items, missing, nil
}

// puller merges server copies into the working tree, keeps the previous
// local files and records what it merged.
type puller struct {
	a       *App
	pl      *planned
	base    string // the deploy marker's commit, "" when unknown
	blobs   *gitdiff.Blobs
	store   PulledStore
	rec     map[string]PulledFile // the record before this pull
	next    map[string]PulledFile // what this pull records
	overlay map[string]meta.OverlayFile
	bk      localBackup // the previous local files
	changed map[string]bool
	copies  [][]byte // server content merged, kept as the next pull's base
	theirs  bool
	ours    bool
}

func (a *App) newPuller(pl *planned, theirs, ours bool) (*puller, error) {
	pu := &puller{a: a, pl: pl, store: a.pulls(pl.sess.Project.Root), next: map[string]PulledFile{}, changed: map[string]bool{},
		overlay: pl.marker.OverlayEntries(), theirs: theirs, ours: ours, bk: a.newLocalBackup(pl.sess)}
	if m := pl.marker; m != nil && pl.repo.HasCommit(m.Commit) {
		pu.base = m.Commit
	}
	var err error
	if pu.rec, err = pu.store.Load(pl.sess.Target.Name); err != nil {
		return nil, Failure(fmt.Errorf("read the pulled record: %w", err))
	}
	if pu.blobs, err = pl.repo.OpenBlobs(); err != nil {
		return nil, Failure(err)
	}
	return pu, nil
}

func (pu *puller) close() {
	if pu.blobs != nil {
		pu.blobs.Close()
	}
}

// named maps the path arguments to items; a path need not exist locally.
func (pu *puller) named(paths []string) ([]deploy.Item, error) {
	m, t := pu.pl.mapper, pu.pl.sess.Target
	var out []deploy.Item
	seen := map[string]bool{}
	for _, p := range paths {
		abs := pu.a.AbsPath(p)
		var items []deploy.Item
		if _, err := os.Lstat(abs); err == nil {
			plan, err := m.FromPaths([]string{abs})
			if err != nil {
				return nil, Usage(err)
			}
			items = plan.Uploads
		} else if it, ok := m.PathItem(abs); ok {
			items = []deploy.Item{it}
		} else {
			return nil, Usagef("%s is outside the local root or ignored", p)
		}
		for _, it := range items {
			if t.IsReleases() && inShared(t.Shared, it.Rel) {
				return nil, Usagef("%s lives in shared/ on the server and push never deploys it; hoist edit %s changes it there", it.Rel, it.Rel)
			}
			if !seen[it.Rel] {
				seen[it.Rel] = true
				out = append(out, it)
			}
		}
	}
	return out, nil
}

// withUnresolved adds the files an earlier pull left conflict markers in,
// when the server's copy alone does not call for a merge.
func (pu *puller) withUnresolved(items []deploy.Item, missing []string) []deploy.Item {
	for _, rel := range slices.Sorted(maps.Keys(pu.rec)) {
		if pu.pl.unresolved(rel, pu.rec[rel]) == 0 || slices.Contains(missing, rel) || slices.ContainsFunc(items, func(it deploy.Item) bool { return it.Rel == rel }) {
			continue
		}
		if it, ok := pu.pl.mapper.PathItem(filepath.Join(pu.pl.mapper.LocalDir, filepath.FromSlash(rel))); ok {
			items = append(items, it)
		}
	}
	return items
}

// beforeConflict is the local file from before the pull that wrote the
// markers; without it, why says what is missing.
func (pu *puller) beforeConflict(r PulledFile) (data []byte, why string) {
	if r.Ours == "" {
		return nil, "hoist pull did not write them, so it has no earlier version of the file"
	}
	data, err := os.ReadFile(filepath.Join(pu.pl.sess.Project.Root, filepath.FromSlash(r.Ours)))
	if err != nil {
		return nil, "the version from before the pull is gone (" + r.Ours + ")"
	}
	return data, ""
}

// pulled is the content one merge read and wrote, for the review's diff.
type pulled struct{ before, after []byte }

// one merges the server copy theirs into the local file of it.
func (pu *puller) one(it deploy.Item, theirs []byte) (PullFile, pulled, error) {
	sum := deploy.SumBytes(theirs)
	f := PullFile{Path: it.Rel, Server: sum}
	ours, err := os.ReadFile(it.Local)
	oursOK := err == nil
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return f, pulled{}, err
	}
	r, recorded := pu.rec[it.Rel]
	if oursOK && !pu.pl.mapper.ConflictsAllowed(it.Rel) {
		f.Line = conflict.Line(ours)
	}
	// An unresolved file takes --theirs and --ours again, also once it was deleted.
	open := f.Line > 0 || !oursOK && r.Marked != "" && (pu.theirs || pu.ours)
	if recorded && r.SHA256 == sum && !open {
		f.Status = PullDone
		return f, pulled{}, nil
	}
	if oursOK && eol.Same(ours, theirs) {
		f.Status, f.LineEndings = PullSame, eol.Only(ours, theirs)
		return f, pulled{}, nil
	}
	base, baseOK, label, err := pu.baseOf(it, ours, oursOK)
	if err != nil {
		return f, pulled{}, err
	}
	if baseOK && eol.Same(base, theirs) && !(open && recorded) {
		f.Status, f.LineEndings = PullUnchanged, eol.Only(base, theirs)
		return f, pulled{}, nil
	}
	next := theirs
	f.Edited = open && oursOK && r.Marked != "" && r.Marked != deploy.SumBytes(ours)
	switch {
	case pu.ours && open:
		var why string
		if next, why = pu.beforeConflict(r); why != "" {
			f.Status, f.Edited, f.Reason = PullConflict, false, fmt.Sprintf("conflict markers, line %d; %s", f.Line, why)
			if f.Line == 0 {
				f.Reason = why
			}
			return f, pulled{}, nil
		}
		f.Status = PullOurs
	case pu.ours:
		f.Status, next = PullOurs, nil
	case open && !pu.theirs: // merging into the markers would nest them
		f.Status, f.Edited, f.Reason = PullConflict, false, fmt.Sprintf("still has conflict markers, line %d", f.Line)
		return f, pulled{}, nil
	case pu.theirs:
		// The server's content in the local file's line endings; hoist get takes its bytes.
		f.Status = PullTheirs
		like := ours
		if !oursOK {
			like = base
		}
		if next, err = gitdiff.KeepLineEndings(theirs, like); err != nil {
			return f, pulled{}, err
		}
	case !oursOK && !baseOK:
		f.Status = PullAdded
	case !oursOK:
		f.Status, f.Reason = PullConflict, "deleted locally, changed on the server; --theirs restores it, --ours keeps it deleted"
		return f, pulled{}, nil
	default:
		for _, b := range [][]byte{ours, base, theirs} {
			if why := gitdiff.Unmergeable(b); why != "" {
				f.Status, f.Reason = PullUnmergeable, why+"; --theirs takes the server's version, --ours keeps yours"
				return f, pulled{}, nil
			}
		}
		l := gitdiff.Labels{Ours: "local", Base: "no common base", Theirs: "server"}
		if baseOK {
			l.Base = label
		} else {
			base = nil
		}
		if next, f.Conflicts, err = gitdiff.MergeFile(ours, base, theirs, l); err != nil {
			return f, pulled{}, err
		}
		f.Status = PullMerged
		if f.Conflicts > 0 {
			f.Status = PullConflict
		}
	}
	if next != nil && !(oursOK && bytes.Equal(next, ours)) {
		if oursOK {
			if f.Backup, err = pu.keep(it.Rel, ours); err != nil {
				return f, pulled{}, err
			}
		}
		if err := writeLocal(it.Local, next); err != nil {
			return f, pulled{}, err
		}
		pu.changed[it.Rel] = true
	}
	rec := PulledFile{SHA256: sum, Size: int64(len(theirs)), PulledAt: pu.a.RT.now().UTC().Truncate(1e9), Base: pu.base, Kept: f.Status == PullOurs}
	if f.Status == PullConflict {
		f.Line = conflict.Line(next)
		rec.Marked, rec.Ours = deploy.SumBytes(next), f.Backup
	} else {
		f.Line = 0
	}
	pu.next[it.Rel] = rec
	pu.copies = append(pu.copies, theirs)
	if next == nil {
		next = ours
	}
	return f, pulled{before: ours, after: next}, nil
}

// baseOf is the common ancestor of the local and the server file: the
// server copy an earlier pull merged while the record names it; for a path
// the marker records as uploaded uncommitted, that upload when the local
// file still holds it; otherwise the file at the base commit.
func (pu *puller) baseOf(it deploy.Item, ours []byte, oursOK bool) (data []byte, ok bool, label string, err error) {
	if r, ok := pu.rec[it.Rel]; ok {
		if b, ok := pu.store.Copy(r.SHA256); ok {
			return b, true, "pulled " + r.PulledAt.Local().Format("2006-01-02 15:04"), nil
		}
	}
	if e, ok := pu.overlay[it.Rel]; ok {
		if oursOK && deploy.SumBytes(ours) == e.SHA256 {
			return ours, true, "uploaded uncommitted", nil
		}
		return nil, false, "", nil
	}
	if pu.base == "" {
		return nil, false, "", nil
	}
	rel, err := filepath.Rel(pu.pl.repo.Root, it.Local)
	if err != nil || strings.HasPrefix(rel, "..") {
		return nil, false, "", nil
	}
	data, ok, err = pu.blobs.Get(pu.base, filepath.ToSlash(rel))
	return data, ok, "deployed " + gitdiff.Short(pu.base), err
}

// keep copies a local file into this pull's backup folder (owner-only).
func (pu *puller) keep(rel string, data []byte) (string, error) { return pu.bk.keep(rel, data) }

func (pu *puller) relBackup() string { return pu.bk.relDir() }

// localBackup keeps local files before a run replaces them, in
// .hoist/pulls/<UTC time>-<target>/files/ (owner-only, ignored by git).
type localBackup struct {
	a      *App
	store  PulledStore
	root   string // the project folder
	target string
	dir    string // created on first use
}

func (a *App) newLocalBackup(s *Session) localBackup {
	return localBackup{a: a, store: a.pulls(s.Project.Root), root: s.Project.Root, target: s.Target.Name}
}

// keep writes data as the previous content of rel and returns where, relative to the project.
func (b *localBackup) keep(rel string, data []byte) (string, error) {
	if b.dir == "" {
		if err := b.store.ensure(); err != nil {
			return "", err
		}
		name := b.a.RT.now().UTC().Format("20060102T150405Z") + "-" + b.target
		dir := filepath.Join(b.store.Dir, name)
		for i := 2; ; i++ {
			if _, err := os.Stat(dir); errors.Is(err, fs.ErrNotExist) {
				break
			}
			dir = filepath.Join(b.store.Dir, fmt.Sprintf("%s-%d", name, i))
		}
		b.dir = dir
	}
	p := filepath.Join(b.dir, "files", filepath.FromSlash(rel))
	if err := private.MkdirAll(filepath.Dir(p)); err != nil {
		return "", err
	}
	if err := private.WriteFile(p, data); err != nil {
		return "", err
	}
	return b.relPath(p), nil
}

func (b *localBackup) relPath(p string) string {
	if r, err := filepath.Rel(b.root, p); err == nil {
		return filepath.ToSlash(r)
	}
	return p
}

// relDir is the backup folder relative to the project, "" when nothing was kept.
func (b *localBackup) relDir() string {
	if b.dir == "" {
		return ""
	}
	return b.relPath(b.dir)
}

// save adds what this pull merged to the record and keeps the server copies.
func (pu *puller) save() error {
	if len(pu.next) == 0 {
		return nil
	}
	for _, b := range pu.copies {
		if err := pu.store.SaveCopy(b); err != nil {
			return err
		}
	}
	return pu.store.Update(pu.pl.sess.Target.Name, func(rec map[string]PulledFile) {
		for p, f := range pu.next {
			rec[p] = f
		}
	})
}

// writeLocal replaces a working-tree file, keeping its mode.
func writeLocal(p string, data []byte) error {
	mode := fs.FileMode(0o644)
	if fi, err := os.Stat(p); err == nil {
		mode = fi.Mode().Perm()
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	tmp := p + ".hoist-pull.tmp"
	if err := os.WriteFile(tmp, data, mode); err != nil {
		return err
	}
	return os.Rename(tmp, p)
}

// pullMessage is the result card of a pull.
func pullMessage(pu *puller, rep *PullReport) Message {
	var notes []Note
	counts := map[string]int{}
	apart := func(f PullFile) string {
		if f.LineEndings {
			return "apart from line endings  " + f.Path
		}
		return " " + f.Path
	}
	for _, f := range rep.Files {
		counts[f.Status]++
		switch f.Status {
		case PullMerged:
			notes = append(notes, okNote("merged  "+f.Path))
		case PullTheirs:
			notes = append(notes, okNote("took the server's version  "+f.Path))
		case PullAdded:
			notes = append(notes, okNote("added from the server  "+f.Path))
		case PullOurs:
			if pu.changed[f.Path] {
				notes = append(notes, okNote("put back your version from before the conflict  "+f.Path))
			} else {
				notes = append(notes, muted("kept the local version  "+f.Path, "the next push replaces the server's"))
			}
		case PullConflict:
			if f.Conflicts > 0 {
				notes = append(notes, badNote(fmt.Sprintf("conflict  %s  (%d %s)", f.Path, f.Conflicts, plural(f.Conflicts, "region"))))
			} else {
				notes = append(notes, badNote("conflict  "+f.Path+"  ("+f.Reason+")"))
			}
		case PullUnmergeable:
			notes = append(notes, warnNote("not merged  "+f.Path+"  ("+f.Reason+")"))
		case PullSame:
			notes = append(notes, muted("already the same locally "+apart(f)))
		case PullDone:
			if pu.theirs {
				notes = append(notes, muted("pulled before, no conflict left  "+f.Path, "hoist get takes the server's version over yours"))
			} else {
				notes = append(notes, muted("pulled before  "+f.Path))
			}
		case PullUnchanged:
			notes = append(notes, muted("unchanged on the server "+apart(f)))
		case PullMissing:
			notes = append(notes, muted("not on the server  "+f.Path, "the next push that includes it uploads it again"))
		}
		if f.Edited {
			notes = append(notes, warnNote("you edited "+f.Path+" after the conflict; that version is in "+f.Backup))
		}
	}
	if n := len(rep.LineEndings); n > 0 {
		notes = append(notes, muted(fmt.Sprintf("%d server %s only in line endings; nothing to merge", n, plural(n, "copy differs", "copies differ"))))
	}
	if rep.Backup != "" {
		notes = append(notes, muted("previous local files in "+rep.Backup+"/"))
	}
	unresolved := counts[PullConflict] + counts[PullUnmergeable]
	written := len(pu.changed)
	switch {
	case unresolved > 0:
		marks, or := 0, ""
		var open []string // files that --theirs and --ours settle
		for _, f := range rep.Files {
			if !f.Unresolved() {
				continue
			}
			if f.Line > 0 {
				marks++
			}
			if !pu.ours && (f.Line == 0 || pu.next[f.Path].Marked+pu.rec[f.Path].Marked != "") {
				open = append(open, f.Path)
			}
		}
		if marks > 0 {
			notes = append(notes, textNote("resolve the markers in the "+plural(marks, "file", "files")+", then run hoist push"))
			or = "or "
		}
		if len(open) > 0 {
			notes = append(notes, pu.pl.sides(or, open...)...)
		}
		return Message{Kind: MessageFail, Title: []string{fmt.Sprintf("%d %s need%s resolving", unresolved, plural(unresolved, "file"), map[bool]string{true: "s", false: ""}[unresolved == 1])}, Notes: notes}
	case len(pu.next) > 0:
		notes = append(notes, textNote("hoist push uploads these files; it expects the server's version now instead of reporting drift"))
		title := fmt.Sprintf("Pulled %d %s from the server", len(pu.next), plural(len(pu.next), "file"))
		if pu.ours {
			title = fmt.Sprintf("Put back your version of %d %s", written, plural(written, "file"))
		}
		if written == 0 {
			title = fmt.Sprintf("Recorded %d %s", len(pu.next), plural(len(pu.next), "file"))
		}
		return Message{Kind: MessageOK, Title: []string{title}, Notes: notes}
	case len(rep.Files) == 0:
		base := "the deployed commit"
		if rep.Base != "" {
			base = gitdiff.Short(rep.Base)
		}
		return Message{Kind: MessageOK, Title: []string{"Nothing to pull: the server matches " + base}, Notes: notes}
	}
	return Message{Kind: MessageOK, Title: []string{"Nothing to pull"}, Notes: notes}
}

// sides are the commands that end a conflict with one side's version, each
// on its own line to copy.
func (pl *planned) sides(or string, rels ...string) []Note {
	path := "<path>"
	if len(rels) == 1 {
		path = pl.local(rels[0])
	}
	pull := "hoist pull" + pl.app.targetFlag(pl.sess)
	return []Note{textNote(or + "take the server's version: " + pull + " --theirs " + path), textNote(or + "keep yours: " + pull + " --ours " + path)}
}

// reviewPull is p in the push review: hoist pull for one drifted upload,
// merged with the server copy the inspection backed up (ADR 045).
type reviewPull struct {
	mu    sync.Mutex // the review merges and diffs off its UI goroutine
	a     *App
	pl    *planned
	o     *op
	pu    *puller
	diffs map[int]string // previous local file → merge, per upload
	rows  map[int]File   // the plan's rows of merged uploads
	// stopped is the conflict that ended the review.
	stopped *PullFile
	merged  []string // working-tree files p merged, in order
}

func (a *App) newReviewPull(pl *planned, o *op) *reviewPull {
	return &reviewPull{a: a, pl: pl, o: o, diffs: map[int]string{}, rows: map[int]File{}}
}

func (rp *reviewPull) close() {
	if rp.pu != nil {
		rp.pu.close()
	}
}

func (rp *reviewPull) row(i int) PullRow {
	rp.mu.Lock()
	defer rp.mu.Unlock()
	ups := rp.o.uploads()
	if i < 0 || i >= len(ups) {
		return PullRow{Err: "no such file"}
	}
	it := ups[i]
	st := rp.o.state(it)
	switch {
	case st.Drift == "":
		return PullRow{Err: "the server has what hoist expected; nothing to merge"}
	case !st.Exists:
		return PullRow{Err: "deleted on the server; nothing to merge"}
	case it.Include || it.Local != filepath.Join(rp.pl.mapper.LocalDir, filepath.FromSlash(it.Rel)):
		return PullRow{Err: "this upload does not come from the working tree; hoist pull " + it.Rel + " after the review"}
	}
	theirs, ok := rp.o.serverCopy(it)
	if !ok {
		return PullRow{Err: "no copy of the server file"}
	}
	if rp.pu == nil {
		pu, err := rp.a.newPuller(rp.pl, false, false)
		if err != nil {
			return PullRow{Err: err.Error()}
		}
		rp.pu = pu
	}
	f, merged, err := rp.pu.one(it, theirs)
	if err == nil {
		err = rp.pu.save()
	}
	if err != nil {
		return PullRow{Err: err.Error()}
	}
	switch f.Status {
	case PullConflict:
		if f.Conflicts == 0 {
			return PullRow{Err: "not merged: " + f.Reason}
		}
		rp.stopped = &f
		return PullRow{Conflict: true}
	case PullUnmergeable:
		return PullRow{Err: "not merged: " + f.Reason}
	case PullMerged:
	default:
		return PullRow{Err: "nothing merged (" + f.Status + ")"}
	}
	if err := rp.o.prep.AcceptPulled(it, sha256.Sum256(theirs)); err != nil {
		return PullRow{Err: err.Error()}
	}
	// The merge is in no commit: the marker lists it as uploaded uncommitted.
	if err := rp.pl.markDirty(rp.o.spec.Uploads); err != nil {
		return PullRow{Err: err.Error()}
	}
	if d, err := gitdiff.UnifiedDiff(it.Rel+" (local)", merged.before, it.Rel+" (merged)", merged.after); err == nil {
		rp.diffs[i] = d
	}
	rp.merged = append(rp.merged, it.Rel)
	delete(rp.o.kept, it.Rel)
	rp.rows[i] = rp.o.planFile(it)
	return PullRow{File: rp.rows[i]}
}

// file is the row of a merged upload; ok is false for other rows.
func (rp *reviewPull) file(i int) (File, bool) {
	if rp == nil {
		return File{}, false
	}
	rp.mu.Lock()
	defer rp.mu.Unlock()
	f, ok := rp.rows[i]
	return f, ok
}

// report says below the review which files p merged: the merge stays in the
// working tree whether the run goes ahead or not.
func (rp *reviewPull) report() {
	if rp == nil {
		return
	}
	rp.mu.Lock()
	files := slices.Clone(rp.merged)
	rp.mu.Unlock()
	if len(files) > 0 {
		rp.a.emit(Pass{Text: "Merged the server's change into " + strings.Join(files, ", ") + " (in the working tree)"})
	}
}

// diff is what came from the server into a merged upload; ok is false for other rows.
func (rp *reviewPull) diff(i int) (string, bool) {
	if rp == nil {
		return "", false
	}
	rp.mu.Lock()
	defer rp.mu.Unlock()
	d, ok := rp.diffs[i]
	return d, ok
}

// conflict reports a merge in the review that left conflict markers: nothing ran.
func (rp *reviewPull) conflict(rep *RunReport) error {
	f := rp.stopped
	rep.Result = "drift"
	notes := []Note{badNote(fmt.Sprintf("conflict  %s  (%d %s)", f.Path, f.Conflicts, plural(f.Conflicts, "region")))}
	if f.Backup != "" {
		notes = append(notes, muted("your previous file is in "+f.Backup))
	}
	notes = append(notes, muted("nothing on the server was changed"),
		textNote("resolve the markers in the file, then run hoist push again"))
	notes = append(notes, rp.pl.sides("or ", f.Path)...)
	rp.a.emit(Message{Kind: MessageFail, Title: []string{"Stopped: the merge of " + f.Path + " left conflicts"}, Notes: notes})
	return Silent(ExitDrift)
}
