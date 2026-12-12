package app

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/rasalas/hoist/internal/deploy"
	"github.com/rasalas/hoist/internal/gitdiff"
	"github.com/rasalas/hoist/internal/meta"
	"github.com/rasalas/hoist/internal/remote"
	"github.com/rasalas/hoist/internal/ui/format"
)

// VerifyOptions are the flags of hoist verify.
type VerifyOptions struct {
	Range     Range // only Since and SinceDate
	Paths     []string
	Ref       string
	Extra     bool
	Fast      bool
	TrustHost bool
	// Jobs is how many connections compare at once; 0 means DefaultJobs.
	Jobs int
}

// DefaultJobs is how many connections verify and mark compare over.
const DefaultJobs = 4

// Verify compares the server with a commit (hoist verify).
func (a *App) Verify(ctx context.Context, o VerifyOptions) error {
	ranged := o.Range.Since != "" || o.Range.SinceDate != ""
	if ranged && o.Ref != "" {
		return Usagef("--since and --since-date always end at HEAD; --ref does not combine with them")
	}
	if ranged && o.Extra {
		return Usagef("--extra looks at whole directories; use it without --since")
	}
	if o.Jobs < 0 || o.Jobs > 32 {
		return Usagef("--jobs must be between 1 and 32")
	}
	pl, err := a.newPlanned(o.Range, o.Paths)
	if err != nil {
		return err
	}
	t := pl.sess.Target
	rep := &VerifyReport{Target: t, Fast: o.Fast, Scope: "all"}
	fail := func(err error) error {
		rep.Result, rep.Error, rep.ExitCode = "error", err.Error(), ExitCode(err)
		a.emit(Report{Doc: rep})
		return err
	}
	ref := o.Ref
	if ref == "" {
		ref = "HEAD"
	}
	rep.Ref = ref
	if pl.repo != nil {
		rg, err := pl.repo.ResolveExact(ref, ref)
		if err != nil {
			return fail(Usage(err))
		}
		rep.Commit = rg.Base // ResolveExact names the ref Base; Head is always HEAD
	} else if len(o.Paths) == 0 || o.Ref != "" {
		return fail(Usagef("not a git repository; pass the paths to verify"))
	}

	a.header("verify", pl.sess)
	defer a.emit(Idle{})
	c, err := a.connect(ctx, t, o.TrustHost)
	if err != nil {
		return fail(Failure(err))
	}
	defer c.Close()
	a.emit(Idle{})
	a.targetCard(pl.sess, c.status())
	if err := pl.readMarker(ctx, c); err != nil {
		if pl.rf.Since == "remote" || ctx.Err() != nil {
			return fail(Failure(remote.Interrupted(ctx, err)))
		}
		a.emit(Warn{Text: "could not read the deploy marker, so files uploaded uncommitted count as mismatches: " + err.Error(), Now: true})
	}
	if err := a.compare(ctx, c, pl, o, rep, "verify"); err != nil {
		return fail(err)
	}
	a.emit(Idle{})
	a.emit(verifyMessage(pl, rep))
	a.emit(Report{Doc: rep})
	if rep.Result != "match" {
		return Silent(ExitDrift)
	}
	return nil
}

// compare checks the server against the wanted files and fills rep;
// command picks the hints of the line that says what is compared.
func (a *App) compare(ctx context.Context, c remote.Client, pl *planned, o VerifyOptions, rep *VerifyReport, command string) error {
	var blobs *gitdiff.Blobs
	if pl.repo != nil {
		b, err := pl.repo.OpenBlobs()
		if err != nil {
			return Failure(err)
		}
		blobs = b
		defer blobs.Close()
	}
	t := pl.sess.Target
	if t.IsReleases() && pl.live == nil {
		a.emit(Busy{Text: "Reading the live release"})
		live, err := needLive(ctx, c, t, "verify")
		a.emit(Idle{})
		if err != nil {
			return err
		}
		pl.live = live
	}
	wants, err := verifyWants(pl, o.Paths, rep.Commit, blobs, rep)
	if err != nil {
		return err
	}
	checks, summed, err := a.releaseSums(ctx, c, pl, wants, o.Fast, func() {
		a.emit(Remark{Text: verifyScope(pl, rep, len(wants), "by checksum on the server", command), Gap: true})
	})
	if !summed && err == nil {
		how := "by content"
		if o.Fast {
			how = "by size only"
		}
		a.emit(Remark{Text: verifyScope(pl, rep, len(wants), how, command), Gap: true})
		jobs := o.Jobs
		if jobs == 0 {
			jobs = DefaultJobs
		}
		checks, err = deploy.Verify(ctx, c, wants, deploy.VerifyOptions{Fast: o.Fast, Jobs: jobs, Dial: a.moreConns(c),
			Warn:     func(m string) { a.emit(Info{Text: m, Now: true}) },
			Progress: func(done, total int) { a.emit(Busy{Text: "Comparing with the server", Done: done, Total: total}) },
			Between:  a.held.touch, // hoist mark compares under the deploy lock
		})
	}
	rep.Fast = rep.Fast && !summed
	a.emit(Idle{})
	if err != nil {
		return Failure(err)
	}
	rep.Checked = len(checks)
	rec := pl.marker.OverlayEntries()
	for _, ch := range checks {
		if ch.Status == deploy.VerifyOK {
			continue
		}
		if ok, err := recordedOverlay(ctx, c, rec, &ch); err != nil {
			return Failure(err)
		} else if ok {
			rep.Overlay = append(rep.Overlay, ch)
			continue
		}
		if ch.Status == deploy.VerifyLineEndings {
			rep.LineEndings = append(rep.LineEndings, ch)
			continue
		}
		rep.Problems = append(rep.Problems, ch)
	}
	if o.Extra {
		known := map[string]bool{}
		for _, w := range wants {
			known[w.Remote] = true
		}
		m := pl.mapper
		skip := func(rel string, isDir bool) bool {
			if t.IsReleases() && inShared(t.Shared, rel) {
				return true
			}
			abs := filepath.Join(m.LocalDir, filepath.FromSlash(rel))
			if isDir {
				return m.SkipsDir(abs)
			}
			return m.Excluded(abs, false)
		}
		a.emit(Busy{Text: "Looking for files only on the server"})
		for _, dir := range extraDirs(pl, o.Paths) {
			ex, err := deploy.Extra(ctx, c, pl.sess.Target.LiveRoot(), dir, known, skip)
			if err != nil {
				return Failure(err)
			}
			for _, ch := range ex {
				if ok, err := recordedOverlay(ctx, c, rec, &ch); err != nil {
					return Failure(err)
				} else if ok {
					rep.Overlay = append(rep.Overlay, ch)
					continue
				}
				rep.Extra = append(rep.Extra, ch)
			}
		}
		if err := a.verifyIgnored(ctx, c, pl, o.Paths, rep); err != nil {
			return Failure(err)
		}
		rep.ExtraDone = true
	}
	rep.Result, rep.ExitCode = "match", ExitOK
	if len(rep.Problems) > 0 || len(rep.Extra) > 0 {
		rep.Result, rep.ExitCode = "mismatch", ExitDrift
	}
	return nil
}

// releaseSums compares a release target's live files with the server's
// sha256 tool in one command; summed is false elsewhere, or without the
// tool. start runs once the tool is known to be there.
func (a *App) releaseSums(ctx context.Context, c remote.Client, pl *planned, wants []deploy.Want, fast bool, start func()) (checks []deploy.Check, summed bool, err error) {
	t := pl.sess.Target
	if !t.IsReleases() || pl.live == nil || pl.live.Current == "" {
		return nil, false, nil
	}
	a.held.touch()
	return deploy.VerifySums(ctx, c, t.LiveRoot(), meta.ReleasePath(t.MetaRoot(), pl.live.Current), wants, fast, func() {
		if start != nil {
			start()
		}
		a.emit(Busy{Text: fmt.Sprintf("Comparing %d %s by checksum on the server", len(wants), plural(len(wants), "file"))})
	})
}

// verifyScope says what verify or mark compares, and how, before it starts.
func verifyScope(pl *planned, rep *VerifyReport, n int, how, command string) string {
	of := "of the working tree"
	if rep.Commit != "" {
		of = "of " + gitdiff.Short(rep.Commit)
	}
	if rep.Scope == "range" {
		of = "changed in " + rangeLabel(pl)
	}
	s := fmt.Sprintf("Comparing %d %s %s %s", n, plural(n, "file"), of, how)
	if command != "verify" || rep.Scope != "all" {
		return s
	}
	if how == "by content" {
		return s + " (whole tree; --since for a range, --fast for sizes only)"
	}
	return s + " (whole tree; --since for a range)"
}

// moreConns opens further connections like c for parallel reads; nil when
// c was not opened by connect.
func (a *App) moreConns(c remote.Client) func(ctx context.Context) (remote.Client, error) {
	cn, ok := c.(*conn)
	if !ok {
		return nil
	}
	var mu sync.Mutex
	return func(ctx context.Context) (remote.Client, error) {
		mu.Lock()
		defer mu.Unlock()
		nc, err := cn.dialer.dial(ctx)
		if err != nil {
			return nil, err
		}
		return a.reconnecting(nc, cn.dialer), nil
	}
}

// recordedOverlay reports whether a file that differs from the commit holds
// what the marker records as uploaded uncommitted (ADR 036), and marks it so.
func recordedOverlay(ctx context.Context, c remote.Client, rec map[string]meta.OverlayFile, ch *deploy.Check) (bool, error) {
	e, ok := rec[ch.Rel]
	if !ok || e.SHA256 == "" || ch.Status == deploy.VerifyMissing {
		return false, nil
	}
	same, err := deploy.MatchesRecorded(ctx, c, ch.Remote, e)
	if err != nil || !same {
		return false, err
	}
	ch.Status, ch.RemoteSize = deploy.VerifyOverlay, e.Size
	return true, nil
}

// verifyWants lists what the server should have for the chosen scope.
func verifyWants(pl *planned, args []string, commit string, blobs *gitdiff.Blobs, rep *VerifyReport) ([]deploy.Want, error) {
	m := pl.mapper
	ranged := pl.rf.Since != "" || pl.rf.SinceDate != ""
	var items []deploy.Item
	var deletes []deploy.Item
	switch {
	case ranged:
		if err := pl.build(); err != nil {
			return nil, err
		}
		rep.Scope = "range"
		rep.Base = pl.report("verify").Base
		items, deletes = pl.plan.Uploads, pl.plan.Deletes
	case len(args) > 0:
		p, err := m.FromPaths(args)
		if err != nil {
			return nil, Usage(err)
		}
		rep.Scope = "paths"
		items = p.Uploads
	default:
		tree, err := pl.repo.Tree(commit)
		if err != nil {
			return nil, Failure(err)
		}
		for _, tf := range tree {
			abs := filepath.Join(pl.repo.Root, filepath.FromSlash(tf.Path))
			rel, err := filepath.Rel(m.LocalDir, abs)
			if err != nil || strings.HasPrefix(rel, "..") || m.Excluded(abs, false) {
				continue
			}
			rel = filepath.ToSlash(rel)
			items = append(items, deploy.Item{Op: deploy.Upload, Rel: rel, Local: abs, Remote: remote.Join(m.Target.LiveRoot(), rel), Size: tf.Size})
		}
		all, err := m.All()
		if err != nil {
			return nil, Usage(err)
		}
		for _, it := range all.Uploads {
			if m.Included(it.Local) {
				items = append(items, it)
			}
		}
	}

	items, deletes = withoutShared(m.Target, items), withoutShared(m.Target, deletes)
	var wants []deploy.Want
	for _, it := range items {
		w, err := wantFor(pl, it, commit, blobs)
		if err != nil {
			return nil, Failure(err)
		}
		wants = append(wants, w)
	}
	for _, it := range deletes {
		wants = append(wants, deploy.Want{Rel: it.Rel, Remote: it.Remote, Absent: true})
	}
	return wants, nil
}

// wantFor takes the committed file when git tracks it, otherwise the
// working-tree file (include patterns, untracked paths).
func wantFor(pl *planned, it deploy.Item, commit string, blobs *gitdiff.Blobs) (deploy.Want, error) {
	w := deploy.Want{Rel: it.Rel, Remote: it.Remote}
	if blobs != nil && commit != "" && !pl.mapper.Included(it.Local) {
		rel, err := filepath.Rel(pl.repo.Root, it.Local)
		if err == nil {
			data, ok, err := blobs.Get(commit, filepath.ToSlash(rel))
			if err != nil {
				return w, err
			}
			if ok {
				w.Size = int64(len(data))
				w.Content = func() ([]byte, error) { return data, nil }
				return w, nil
			}
		}
	}
	fi, err := os.Stat(it.Local)
	if os.IsNotExist(err) {
		w.Absent = true
		return w, nil
	}
	if err != nil {
		return w, err
	}
	local := it.Local
	w.Size = fi.Size()
	w.Content = func() ([]byte, error) { return os.ReadFile(local) }
	return w, nil
}

// extraDirs are the remote directories --extra walks.
func extraDirs(pl *planned, args []string) []string {
	m := pl.mapper
	if len(args) == 0 {
		return []string{m.Target.LiveRoot()}
	}
	var dirs []string
	for _, p := range args {
		abs := pl.app.AbsPath(p)
		if fi, err := os.Stat(abs); err != nil || !fi.IsDir() {
			continue
		}
		rel, err := filepath.Rel(m.LocalDir, abs)
		if err != nil || strings.HasPrefix(rel, "..") {
			continue
		}
		dirs = append(dirs, remote.Join(m.Target.LiveRoot(), filepath.ToSlash(rel)))
	}
	return dirs
}

// verifyCompare names what the server was compared with.
func verifyCompare(pl *planned, rep *VerifyReport) []string {
	what := []string{"working tree (not a git repository)"}
	if rep.Commit != "" {
		what = []string{rep.Ref, pl.repo.Describe(rep.Commit)}
	}
	if rep.Scope == "range" {
		what = append(what, rangeLabel(pl))
	}
	if pl.live != nil && pl.live.Current != "" {
		what = append(what, "release "+pl.live.Current)
	}
	if rep.Fast {
		what = append(what, "sizes only")
	}
	what[0] = "compared with " + what[0]
	return what
}

// verifyMessage is the result card of a verify.
func verifyMessage(pl *planned, rep *VerifyReport, more ...Note) Message {
	notes := []Note{muted(verifyCompare(pl, rep)...)}
	shown := 0
	add := func(n Note) {
		if shown < 200 {
			notes = append(notes, n)
		}
		shown++
	}
	maybe := 0 // with --fast, listed after the others
	for _, ch := range rep.Problems {
		switch {
		case ch.Status == deploy.VerifyMissing:
			add(badNote("missing on the server  " + ch.Rel))
		case ch.MaybeLineEndings:
			maybe++
		case ch.Status == deploy.VerifyDiffers:
			detail := "same size, different content"
			if ch.LocalSize != ch.RemoteSize {
				detail = fmt.Sprintf("local %s, server %s", format.Size(ch.LocalSize), format.Size(ch.RemoteSize))
			}
			add(badNote("different  " + ch.Rel + "  (" + detail + ")"))
		case ch.Status == deploy.VerifyUnexpected:
			add(warnNote("deleted locally, still on the server  " + ch.Rel))
		}
	}
	for _, ch := range rep.Extra {
		add(warnNote("only on the server  " + ch.Rel + "  (" + format.Size(ch.RemoteSize) + ")"))
	}
	for _, ch := range rep.Overlay {
		add(muted("uploaded uncommitted, recorded  " + ch.Rel))
	}
	if shown > 200 {
		notes = append(notes, muted(fmt.Sprintf("and %d more (--json lists all)", shown-200)))
	}
	notes = append(notes, ignoredNotes(rep)...)
	notes = append(notes, lineEndingNotes(rep, maybe)...)
	notes = append(notes, more...)
	if rep.Result == "match" {
		n := rep.Checked - len(rep.Overlay)
		msg := fmt.Sprintf("All %d files match", n)
		if n == 1 {
			msg = "The 1 file matches"
		}
		if rep.Fast {
			msg += " by size"
		}
		switch k := len(rep.LineEndings); {
		case k > 0 && k == n:
			msg += " apart from line endings"
		case k > 0:
			msg += fmt.Sprintf("; %d of them with other line endings", k)
		}
		if rep.ExtraDone {
			msg += "; no extra files on the server"
		}
		if k := len(rep.Ignored); k > 0 {
			msg += "; " + ignoredCount(k)
		}
		if k := len(rep.Overlay); k > 0 {
			msg += fmt.Sprintf("; %d uploaded uncommitted as recorded", k)
		}
		return Message{Kind: MessageOK, Title: []string{msg}, Notes: notes}
	}
	title := []string{
		fmt.Sprintf("%d of %d %s do not match", len(rep.Problems), rep.Checked, plural(rep.Checked, "file")),
		fmt.Sprintf("%d extra on the server", len(rep.Extra))}
	if k := len(rep.LineEndings); k > 0 {
		title = append(title, fmt.Sprintf("%d with other line endings", k))
	}
	if k := len(rep.Ignored); k > 0 {
		title = append(title, ignoredCount(k))
	}
	return Message{Kind: MessageFail, Notes: notes, Title: title}
}

// maxLineEndingRows keeps the list short: a project can have hundreds.
const maxLineEndingRows = 5

// lineEndingNotes list the files that differ only in line endings, which
// are no mismatch, and the maybe mismatches of --fast that could be such files.
func lineEndingNotes(rep *VerifyReport, maybe int) []Note {
	var notes []Note
	for i, ch := range rep.LineEndings {
		if i == maxLineEndingRows {
			notes = append(notes, muted(fmt.Sprintf("and %d more that differ only in line endings (--json lists all)", len(rep.LineEndings)-i)))
			break
		}
		notes = append(notes, muted(fmt.Sprintf("only the line endings differ  %s  (local %s, server %s)", ch.Rel, ch.LocalEOL, ch.RemoteEOL)))
	}
	if maybe == 0 {
		return notes
	}
	shown := 0
	for _, ch := range rep.Problems {
		if !ch.MaybeLineEndings {
			continue
		}
		if shown++; shown > maxLineEndingRows {
			notes = append(notes, warnNote(fmt.Sprintf("and %d more, maybe only line endings (--json lists all)", maybe-maxLineEndingRows)))
			break
		}
		notes = append(notes, warnNote(fmt.Sprintf("different size, maybe only line endings  %s  (local %s, server %s)", ch.Rel, format.Size(ch.LocalSize), format.Size(ch.RemoteSize))))
	}
	return append(notes, muted("--fast downloads nothing; without it, hoist tells other line endings from real differences"))
}
