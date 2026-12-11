package app

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"

	"github.com/rasalas/hoist/internal/config"
	"github.com/rasalas/hoist/internal/deploy"
	"github.com/rasalas/hoist/internal/eol"
	"github.com/rasalas/hoist/internal/gitdiff"
	"github.com/rasalas/hoist/internal/meta"
	"github.com/rasalas/hoist/internal/remote"
	"github.com/rasalas/hoist/internal/ui/format"
)

// GetOptions are the flags of hoist get.
type GetOptions struct {
	Paths     []string
	Yes       bool // no question; local content in no commit still needs Overwrite
	Overwrite bool // replace local files whose content is in no commit
	TrustHost bool
}

// GetReport is the result of hoist get.
type GetReport struct {
	Target   *config.Target
	Result   string // downloaded, nothing, error
	ExitCode int
	Files    []GetFile
	Skipped  []GetSkip
	Ignored  int    // files below a named folder that the ignore rules leave out
	Backup   string // folder with the previous local files, relative to the project
	Error    string
}

// What get did to a file (GetFile.Status).
const (
	GetCreated     = "created"     // no local file before
	GetOverwritten = "overwritten" // the local file held something else
	GetSame        = "same"        // the local file already held the server's content
	GetPending     = "pending"     // downloaded but not written: the run stopped before
)

// GetFile is one downloaded file.
type GetFile struct {
	Path   string // below the local root
	Remote string
	Size   int64
	SHA256 string
	Status string
	// Unsaved: the local file held content that no commit has (or there is no git).
	Unsaved  bool
	Backup   string // the previous local file, relative to the project
	Recorded bool   // added to the pulled record (ADR 045)
	// LineEndings: the local file had the server's content with other line endings.
	LineEndings bool
}

// GetSkip is a server path get left alone.
type GetSkip struct{ Path, Reason string }

// Get downloads files and folders from the server into the working tree as
// they are (hoist get, ADR 051). It never writes to the server.
func (a *App) Get(ctx context.Context, o GetOptions) error {
	if len(o.Paths) == 0 {
		return Usagef("name the files or folders to download")
	}
	s, err := a.LoadSession()
	if err != nil {
		return err
	}
	pl, err := a.plannedFor(s, Range{}, nil)
	if err != nil {
		return err
	}
	defer pl.close()
	t := s.Target
	rep := &GetReport{Target: t}
	g := &getter{a: a, pl: pl, rep: rep, bk: a.newLocalBackup(s), seen: map[string]bool{}}
	defer g.cleanup()
	fail := func(err error) error {
		rep.Result, rep.Error, rep.ExitCode = "error", err.Error(), ExitCode(err)
		a.emit(Report{Doc: rep})
		return err
	}
	wants, err := g.wants(o.Paths)
	if err != nil {
		return fail(err)
	}
	a.header("get", s)
	defer a.emit(Idle{})
	c, err := a.connect(ctx, t, o.TrustHost)
	if err != nil {
		return fail(Failure(err))
	}
	defer c.Close()
	var status []Note
	if pl.repo != nil {
		a.emit(Busy{Text: "Reading the deploy marker"})
		if err := pl.readMarker(ctx, c); err != nil {
			return fail(Failure(err))
		}
		status = markerNotes(pl.marker, pl.markerRead)
	}
	if t.IsReleases() {
		live, err := needLive(ctx, c, t, "get")
		if err != nil {
			a.emit(Idle{})
			return fail(err)
		}
		pl.live = live
		status = liveNotes(pl.marker, live)
	}
	a.emit(Idle{})
	a.targetCard(s, append(c.status(), status...))

	for _, w := range wants {
		if err := g.list(ctx, c, w); err != nil {
			return fail(err)
		}
	}
	if err := g.download(ctx, c); err != nil {
		return fail(err)
	}
	if err := g.compare(); err != nil {
		return fail(Failure(err))
	}
	writes := g.writes()
	if len(writes) == 0 {
		rep.Result = "nothing"
		a.emit(getMessage(rep))
		a.emit(Report{Doc: rep})
		return nil
	}
	a.emit(PlanCard{Plan: g.plan(writes)})
	if err := g.confirm(o, writes); err != nil {
		if errors.Is(err, ErrCancelled) {
			return err
		}
		return fail(err)
	}
	if err := g.write(ctx, writes); err != nil {
		rep.Backup = g.bk.relDir()
		return fail(err)
	}
	rep.Backup = g.bk.relDir()
	if err := g.record(); err != nil {
		a.emit(Warn{Text: "could not update the pulled record: " + err.Error()})
	}
	rep.Result = "downloaded"
	a.emit(getMessage(rep))
	a.emit(Report{Doc: rep})
	return nil
}

// getter collects, downloads and writes the files of one hoist get.
type getter struct {
	a     *App
	pl    *planned
	rep   *GetReport
	bk    localBackup
	seen  map[string]bool
	items []getItem
	stage string // owner-only folder with the downloaded files until they are written
}

type getItem struct {
	rel, local, remote string
	size               int64
	staged             string
	sum                string
	file               int // index in rep.Files
}

type getWant struct {
	arg, rel string
}

// wants maps the path arguments to paths below the local root.
func (g *getter) wants(paths []string) ([]getWant, error) {
	m := g.pl.mapper
	var out []getWant
	for _, p := range paths {
		abs := g.a.AbsPath(p)
		rel, err := filepath.Rel(m.LocalDir, abs)
		if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
			return nil, Usagef("%s is outside the local root %s, which maps to the server's %s", p, g.a.RelPath(m.LocalDir), g.pl.sess.Target.LiveRoot())
		}
		rel = filepath.ToSlash(rel)
		if rel != "." && (m.Builtin(abs, true) || meta.IsReserved(rel)) {
			return nil, Usagef("%s belongs to git or hoist; hoist get never writes there", p)
		}
		out = append(out, getWant{arg: p, rel: rel})
	}
	return out, nil
}

// remotePath is where the server keeps rel: the live tree, or shared/ for a
// shared path of a release target.
func (g *getter) remotePath(rel string) string {
	t := g.pl.sess.Target
	if t.IsReleases() && rel != "." && inShared(t.Shared, rel) {
		return remote.Join(t.SharedRoot(), rel)
	}
	if rel == "." {
		return t.LiveRoot()
	}
	return remote.Join(t.LiveRoot(), rel)
}

// list adds the files of one argument: a file as it is, a folder walked with
// the ignore rules, which a named file does not need to pass.
func (g *getter) list(ctx context.Context, c remote.Client, w getWant) error {
	rp := g.remotePath(w.rel)
	g.a.emit(Busy{Text: "Looking at " + w.rel + " on the server"})
	e, err := c.Stat(ctx, rp)
	if errors.Is(err, fs.ErrNotExist) {
		return Usagef("%s is not on the server (%s)", w.arg, rp)
	}
	if err != nil {
		return Failure(fmt.Errorf("%s: %w", rp, remote.Interrupted(ctx, err)))
	}
	if !e.IsDir {
		g.add(w.rel, rp, e.Size)
		return nil
	}
	m := g.pl.mapper
	err = remote.Walk(ctx, c, rp, func(e remote.Entry) error {
		sub, ok := remote.Rel(rp, e.Path)
		if !ok {
			return nil
		}
		rel := path.Join(w.rel, sub)
		abs := filepath.Join(m.LocalDir, filepath.FromSlash(rel))
		switch {
		case meta.IsReserved(rel) || m.Builtin(abs, e.IsDir):
			if e.IsDir {
				return remote.ErrSkipDir
			}
		case e.IsLink:
			g.rep.Skipped = append(g.rep.Skipped, GetSkip{rel, "a link on the server; name its target to download it"})
			if e.IsDir {
				return remote.ErrSkipDir
			}
		case e.IsDir:
			if m.SkipsDir(abs) {
				return remote.ErrSkipDir
			}
		case m.Excluded(abs, false):
			g.rep.Ignored++
		default:
			g.add(rel, e.Path, e.Size)
		}
		return nil
	})
	return remote.Interrupted(ctx, err)
}

func (g *getter) add(rel, remotePath string, size int64) {
	if g.seen[rel] {
		return
	}
	g.seen[rel] = true
	if !filepath.IsLocal(filepath.FromSlash(rel)) {
		// A server name like `..\x` would leave the local root on Windows.
		g.rep.Skipped = append(g.rep.Skipped, GetSkip{rel, "a name this disk cannot hold"})
		return
	}
	local := filepath.Join(g.pl.mapper.LocalDir, filepath.FromSlash(rel))
	g.items = append(g.items, getItem{rel: rel, local: local, remote: remotePath, size: size})
}

// download copies every file into the staging folder; nothing local changes yet.
func (g *getter) download(ctx context.Context, c remote.Client) error {
	sort.Slice(g.items, func(i, j int) bool { return g.items[i].rel < g.items[j].rel })
	if len(g.items) == 0 {
		return nil
	}
	store := g.a.pulls(g.pl.sess.Project.Root)
	if err := store.ensure(); err != nil {
		return Failure(err)
	}
	dir, err := os.MkdirTemp(store.Dir, ".get-")
	if err != nil {
		return Failure(err)
	}
	g.stage = dir
	for i := range g.items {
		it := &g.items[i]
		g.a.emit(Busy{Text: "Downloading", Done: i + 1, Total: len(g.items), Detail: []string{it.rel}})
		it.staged = filepath.Join(dir, fmt.Sprintf("%06d", i))
		f, err := os.OpenFile(it.staged, os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0o600)
		if err != nil {
			return Failure(err)
		}
		h := sha256.New()
		cw := &countWriter{w: io.MultiWriter(f, h)}
		err = c.Download(ctx, it.remote, cw, 0)
		if cerr := f.Close(); err == nil {
			err = cerr
		}
		if err != nil {
			return Failure(fmt.Errorf("download %s: %w", it.rel, remote.Interrupted(ctx, err)))
		}
		it.size, it.sum = cw.n, hex.EncodeToString(h.Sum(nil))
	}
	g.a.emit(Idle{})
	return nil
}

// compare sorts the downloads into new, changed and unchanged local files.
func (g *getter) compare() error {
	var blobs *gitdiff.Blobs
	if g.pl.repo != nil {
		b, err := g.pl.repo.OpenBlobs()
		if err == nil {
			blobs = b
			defer blobs.Close()
		}
	}
	for i := range g.items {
		it := &g.items[i]
		f := GetFile{Path: it.rel, Remote: it.remote, Size: it.size, SHA256: it.sum, Status: GetCreated}
		fi, err := os.Lstat(it.local)
		switch {
		case errors.Is(err, fs.ErrNotExist):
		case err != nil:
			return err
		case fi.IsDir():
			g.rep.Skipped = append(g.rep.Skipped, GetSkip{it.rel, "a folder in the working tree"})
			it.file = -1
			continue
		case !fi.Mode().IsRegular():
			g.rep.Skipped = append(g.rep.Skipped, GetSkip{it.rel, "not a regular file in the working tree"})
			it.file = -1
			continue
		default:
			local, err := os.ReadFile(it.local)
			if err != nil {
				return err
			}
			if deploy.SumBytes(local) == it.sum {
				f.Status = GetSame
			} else {
				f.Status = GetOverwritten
				f.Unsaved = !g.committed(blobs, it.local, local)
				if server, err := eol.OfFile(it.staged); err == nil {
					f.LineEndings = eol.Of(local).Same(server)
				}
			}
		}
		it.file = len(g.rep.Files)
		g.rep.Files = append(g.rep.Files, f)
	}
	return nil
}

// committed reports whether HEAD holds the local content, line endings
// aside, so overwriting it loses nothing git cannot bring back.
func (g *getter) committed(blobs *gitdiff.Blobs, abs string, local []byte) bool {
	if blobs == nil {
		return false
	}
	rel, err := filepath.Rel(g.pl.repo.Root, abs)
	if err != nil || strings.HasPrefix(rel, "..") {
		return false
	}
	head, ok, err := blobs.Get("HEAD", filepath.ToSlash(rel))
	return err == nil && ok && eol.Same(head, local)
}

// writes are the items that change the working tree.
func (g *getter) writes() []*getItem {
	var out []*getItem
	for i := range g.items {
		it := &g.items[i]
		if it.file >= 0 && g.rep.Files[it.file].Status != GetSame {
			out = append(out, it)
		}
	}
	return out
}

func (g *getter) plan(writes []*getItem) Plan {
	t := g.pl.sess.Target
	p := Plan{Title: "Download from " + t.Name, Summary: true, Meta: []string{"into the working tree; the server stays as it is"}}
	for _, it := range writes {
		f := g.rep.Files[it.file]
		row := File{Path: f.Path, Change: Added, Size: f.Size, LineEndings: f.LineEndings}
		if f.Status == GetOverwritten {
			row.Change = Modified
			if f.Unsaved {
				row.Drift = "the local file has changes in no commit; hoist keeps a copy in " + config.PullsDir + "/"
			}
		}
		p.Files = append(p.Files, row)
	}
	p.Notes = g.notes()
	return p
}

// notes describe what get leaves alone.
func (g *getter) notes() []Note {
	var notes []Note
	same, endings := 0, 0
	for _, f := range g.rep.Files {
		if f.Status == GetSame {
			same++
		}
		if f.LineEndings {
			endings++
		}
	}
	if endings > 0 {
		notes = append(notes, muted(fmt.Sprintf("%d %s only in line endings; hoist get takes the server's", endings, plural(endings, "file differs", "files differ"))))
	}
	if same > 0 {
		notes = append(notes, muted(fmt.Sprintf("%d %s already the same locally", same, plural(same, "file is", "files are"))))
	}
	if n := g.rep.Ignored; n > 0 {
		notes = append(notes, muted(fmt.Sprintf("skipped %d ignored %s; name a file to download it anyway", n, plural(n, "file"))))
	}
	for _, sk := range g.rep.Skipped {
		notes = append(notes, muted("skipped  "+sk.Path, sk.Reason))
	}
	return notes
}

// confirm asks before the working tree changes. Overwriting content that
// is in no commit needs a person's yes or --overwrite.
func (g *getter) confirm(o GetOptions, writes []*getItem) error {
	var created, overwritten, unsaved int
	var lost []string
	for _, it := range writes {
		f := g.rep.Files[it.file]
		switch {
		case f.Status == GetCreated:
			created++
		case f.Unsaved:
			unsaved++
			overwritten++
			lost = append(lost, f.Path)
		default:
			overwritten++
		}
	}
	if o.Yes {
		if unsaved > 0 && !o.Overwrite {
			g.a.emit(Fail{Text: fmt.Sprintf("refusing to overwrite %d local %s with changes in no commit:", unsaved, plural(unsaved, "file")),
				Lines: append(lost, "Commit or stash them, or pass --overwrite (hoist keeps a copy in "+config.PullsDir+"/).")})
			return Silent(ExitUsage)
		}
		return nil
	}
	q := fmt.Sprintf("Download %d %s into the working tree?", len(writes), plural(len(writes), "file"))
	if overwritten > 0 {
		q = fmt.Sprintf("Create %d and overwrite %d local %s?", created, overwritten, plural(overwritten, "file"))
	}
	if unsaved > 0 {
		q = fmt.Sprintf("Overwrite %d local %s with changes in no commit (and write %d more)?", unsaved, plural(unsaved, "file"), len(writes)-unsaved)
	}
	switch ok, err := g.a.Ask.YesNo(q, unsaved == 0); {
	case errors.Is(err, ErrNoPerson):
		lines := []string{"Re-run with --yes."}
		if unsaved > 0 {
			lines = []string{"Re-run with --yes --overwrite to replace local changes that are in no commit."}
		}
		g.a.emit(Fail{Text: "refusing to run hoist get without confirmation.", Lines: lines})
		return Silent(ExitUsage)
	case err != nil:
		return err
	case !ok:
		return ErrCancelled
	}
	return nil
}

// write moves the downloads into the working tree, keeping each previous
// local file first. ctrl+c stops between files.
func (g *getter) write(ctx context.Context, writes []*getItem) error {
	for _, it := range writes {
		f := &g.rep.Files[it.file]
		if err := ctx.Err(); err != nil {
			g.pending(writes)
			return err
		}
		mode := fs.FileMode(0o644)
		if f.Status == GetOverwritten {
			fi, err := os.Stat(it.local)
			if err != nil {
				g.pending(writes)
				return Failure(err)
			}
			mode = fi.Mode().Perm()
			prev, err := os.ReadFile(it.local)
			if err == nil {
				f.Backup, err = g.bk.keep(it.rel, prev)
			}
			if err != nil {
				g.pending(writes)
				return Failure(fmt.Errorf("keep %s: %w", it.rel, err))
			}
		}
		if err := place(it.staged, it.local, mode); err != nil {
			g.pending(writes)
			return Failure(fmt.Errorf("write %s: %w", it.rel, err))
		}
		it.staged = ""
	}
	return nil
}

// pending marks the files a stopped run did not write.
func (g *getter) pending(writes []*getItem) {
	for _, it := range writes {
		if it.staged != "" {
			g.rep.Files[it.file].Status = GetPending
		}
	}
}

// place moves a staged download to dest with mode.
func place(staged, dest string, mode fs.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		return err
	}
	if err := os.Chmod(staged, mode); err != nil {
		return err
	}
	if err := os.Rename(staged, dest); err == nil {
		return nil
	}
	// Another file system (an absolute local_root): copy instead.
	data, err := os.ReadFile(staged)
	if err != nil {
		return err
	}
	tmp := dest + ".hoist-get.tmp"
	if err := os.WriteFile(tmp, data, mode); err != nil {
		return err
	}
	if err := os.Rename(tmp, dest); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return os.Remove(staged)
}

func (g *getter) cleanup() {
	if g.stage != "" {
		_ = os.RemoveAll(g.stage)
	}
}

// record adds the written files whose server content is not what the deploy
// marker says is deployed to the pulled record, so the next push expects it
// there instead of reporting drift (ADR 045, 051).
func (g *getter) record() error {
	pl := g.pl
	if pl.repo == nil {
		return nil
	}
	t := pl.sess.Target
	store := g.a.pulls(pl.sess.Project.Root)
	rec, err := store.Load(t.Name)
	if err != nil {
		return err
	}
	base := "HEAD"
	if m := pl.marker; m != nil && pl.repo.HasCommit(m.Commit) {
		base = m.Commit
	}
	blobs, err := pl.repo.OpenBlobs()
	if err != nil {
		return err
	}
	defer blobs.Close()
	overlay := pl.marker.OverlayEntries()
	next := map[string]PulledFile{}
	for i := range g.items {
		it := &g.items[i]
		if it.file < 0 {
			continue
		}
		f := &g.rep.Files[it.file]
		if f.Status != GetCreated && f.Status != GetOverwritten {
			continue
		}
		pi, ok := pl.mapper.PathItem(it.local)
		if !ok || pl.mapper.Included(it.local) || (t.IsReleases() && inShared(t.Shared, pi.Rel)) {
			continue
		}
		data, err := os.ReadFile(it.local)
		if err != nil || deploy.SumBytes(data) != f.SHA256 {
			continue
		}
		expect := ""
		if r, ok := rec[it.rel]; ok {
			expect = r.SHA256
		} else if e, ok := overlay[it.rel]; ok {
			expect = e.SHA256
		} else if rel, err := filepath.Rel(pl.repo.Root, it.local); err == nil && !strings.HasPrefix(rel, "..") {
			if b, ok, err := blobs.Get(base, filepath.ToSlash(rel)); err == nil && ok && eol.Same(b, data) {
				continue // the push expects it as it is
			}
		}
		if expect == f.SHA256 {
			continue
		}
		if err := store.SaveCopy(data); err != nil {
			return err
		}
		recBase := ""
		if base != "HEAD" {
			recBase = base
		}
		next[it.rel] = PulledFile{SHA256: f.SHA256, Size: f.Size, PulledAt: g.a.RT.now().UTC().Truncate(1e9), Base: recBase}
		f.Recorded = true
	}
	if len(next) == 0 {
		return nil
	}
	return store.Update(t.Name, func(rec map[string]PulledFile) {
		for p, f := range next {
			rec[p] = f
		}
	})
}

// getMessage is the result card of hoist get.
func getMessage(rep *GetReport) Message {
	var notes []Note
	written, recorded := 0, 0
	var size int64
	for _, f := range rep.Files {
		switch f.Status {
		case GetCreated:
			notes = append(notes, okNote("created  "+f.Path))
		case GetOverwritten:
			notes = append(notes, okNote("overwrote  "+f.Path))
		default:
			continue
		}
		written++
		size += f.Size
		if f.Recorded {
			recorded++
		}
	}
	if rep.Backup != "" {
		notes = append(notes, muted("previous local files in "+rep.Backup+"/"))
	}
	if recorded > 0 {
		notes = append(notes, textNote(fmt.Sprintf("the server's version of %d %s differs from the deployed commit; hoist push expects it there now instead of reporting drift",
			recorded, plural(recorded, "file"))))
	}
	if written == 0 {
		title := "Nothing to download: the local files match the server"
		if len(rep.Files) == 0 {
			title = "Nothing to download"
		}
		g := &getter{rep: rep}
		return Message{Kind: MessageOK, Title: []string{title}, Notes: g.notes()}
	}
	return Message{Kind: MessageOK, Title: []string{fmt.Sprintf("Downloaded %d %s", written, plural(written, "file")), format.Size(size)}, Notes: notes}
}
