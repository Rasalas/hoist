package app

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strings"

	"github.com/rasalas/hoist/internal/config"
	"github.com/rasalas/hoist/internal/conflict"
	"github.com/rasalas/hoist/internal/deploy"
	"github.com/rasalas/hoist/internal/editor"
	"github.com/rasalas/hoist/internal/eol"
	"github.com/rasalas/hoist/internal/gitdiff"
	"github.com/rasalas/hoist/internal/meta"
	"github.com/rasalas/hoist/internal/private"
	"github.com/rasalas/hoist/internal/remote"
	"github.com/rasalas/hoist/internal/ui/format"
)

// DefaultMaxEditSize is the default of hoist edit --max-size.
const DefaultMaxEditSize = "5MiB"

// EditOptions are the flags of hoist edit.
type EditOptions struct {
	Path      string // empty: pick one
	MaxSize   string
	From      string // local file the editor starts with; the server file may not exist yet
	Yes       bool
	TrustHost bool
	// AllowConflicts uploads a file with unresolved conflict markers (ADR 058).
	AllowConflicts bool
}

// editSession is one file being edited in a private temp folder.
type editSession struct {
	a      *App
	sess   *Session
	client remote.Client
	arg    string // the path as the person gave it
	remote string // remote path
	rel    string // below the remote root, or the absolute path outside it
	dir    string // private temp folder
	file   string
	orig   []byte
	exists bool   // the server had the file when editing started
	local  string // working-tree file, when git tracks it
	keep   bool   // leave the temp folder behind (drift, conflict markers)
	// allowConflicts: the flag or the config lets conflict markers through.
	allowConflicts bool
}

// Edit edits one server file in the user's editor and uploads it (hoist edit).
func (a *App) Edit(ctx context.Context, o EditOptions) error {
	if o.From != "" && o.Path == "" {
		return Usagef("--from needs the server path to write, e.g. hoist edit .env --from .env.example")
	}
	if !a.RT.StdinTTY || !a.RT.StdoutTTY {
		return Usagef("hoist edit needs a terminal for the editor; there is no --json or CI mode")
	}
	limit, err := format.ParseSize(o.MaxSize)
	if err != nil {
		return Usagef("--max-size: %v", err)
	}
	s, err := a.LoadSession()
	if err != nil {
		return err
	}
	t := s.Target
	a.header("edit", s)
	defer a.emit(Idle{})
	c, err := a.connect(ctx, t, o.TrustHost)
	if err != nil {
		return Failure(err)
	}
	defer c.Close()
	a.emit(Idle{})
	a.targetCard(s, c.status())
	target := o.Path
	if target == "" {
		if target, err = a.pickRemote(ctx, s, c, PickFile); err != nil {
			return err
		}
	}
	e, err := a.openEdit(ctx, s, c, target, limit, o.From)
	if err != nil {
		return err
	}
	defer e.cleanup()
	e.allowConflicts = e.allowConflicts || o.AllowConflicts
	if err := e.runEditor(ctx); err != nil {
		return err
	}
	_, err = e.review(ctx, o.Yes && !t.IsLive())
	return err
}

// RemoteDir resolves a user-supplied path against the remote root.
func RemoteDir(root, arg string) string {
	if arg == "" || arg == "." {
		if root == "" {
			return "."
		}
		return root
	}
	if path.IsAbs(arg) {
		return arg
	}
	return remote.Join(root, arg)
}

// openEdit checks the remote file and downloads it into a private temp
// folder. With from, the editor starts with that local file instead, and the
// server file may be missing.
func (a *App) openEdit(ctx context.Context, s *Session, c remote.Client, arg string, limit int64, from string) (*editSession, error) {
	t := s.Target
	p, rel, err := editTarget(t, remote.Home(c), arg)
	if err != nil {
		return nil, err
	}
	if meta.IsReserved(p) {
		if meta.IsLeftover(path.Base(p)) {
			return nil, Usagef("%s is a temp file of an interrupted run; hoist clean removes it", p)
		}
		return nil, Usagef("%s is below .hoist/, where hoist keeps its deploy marker; hoist edit leaves it alone", p)
	}
	exists := true
	ent, err := c.Stat(ctx, p)
	switch {
	case errors.Is(err, fs.ErrNotExist) && from != "":
		exists = false
	case errors.Is(err, fs.ErrNotExist):
		return nil, Usagef("%s does not exist on the server; hoist edit %s --from <local file> creates it from a local file", p, arg)
	case err != nil:
		return nil, failuref("check %s: %w", p, err)
	case ent.IsDir:
		return nil, Usagef("%s is a directory; hoist edit opens a single file", p)
	case ent.Size > limit:
		return nil, Usagef("%s is %s, above the --max-size limit of %s", p, format.Size(ent.Size), format.Size(limit))
	}
	var data []byte
	if exists {
		var buf bytes.Buffer
		if err := c.Download(ctx, p, &buf, limit+1); err != nil {
			return nil, failuref("download %s: %w", p, err)
		}
		data = buf.Bytes()
		if int64(len(data)) > limit {
			return nil, Usagef("%s is larger than the --max-size limit of %s", p, format.Size(limit))
		}
		if isBinary(data) {
			return nil, Usagef("%s looks like a binary file (it contains NUL bytes); hoist edit only opens text files", p)
		}
	}
	start := data
	if from != "" {
		if start, err = readFrom(a.AbsPath(from), limit); err != nil {
			return nil, err
		}
	}
	dir, err := private.MkdirTemp(a.RT.TempDir, "hoist-edit-*")
	if err != nil {
		return nil, Failure(err)
	}
	e := &editSession{a: a, sess: s, client: c, arg: arg, remote: p, rel: rel, dir: dir, file: filepath.Join(dir, path.Base(p)), orig: data, exists: exists}
	if err := private.WriteFile(e.file, start); err != nil {
		e.cleanup()
		return nil, Failure(err)
	}
	if len(t.AllowConflictMarkers) > 0 && !path.IsAbs(rel) {
		m, err := deploy.NewMapper(s.Project.Root, t)
		if err != nil {
			e.cleanup()
			return nil, Usage(err)
		}
		e.allowConflicts = m.ConflictsAllowed(strings.TrimPrefix(rel, meta.SharedDir+"/"))
	}
	if lrel, ok := remote.Rel(t.LiveRoot(), p); ok && !t.IsReleases() {
		local := filepath.Join(t.LocalDir(s.Project.Root), filepath.FromSlash(lrel))
		if gitdiff.Tracked(local) {
			e.local = local
		}
	}
	return e, nil
}

func isBinary(b []byte) bool { return bytes.IndexByte(b[:min(len(b), 8<<10)], 0) >= 0 }

// readFrom reads the local file hoist edit --from starts with.
func readFrom(p string, limit int64) ([]byte, error) {
	fi, err := os.Stat(p)
	switch {
	case err != nil:
		return nil, Usagef("--from: %v", err)
	case fi.IsDir():
		return nil, Usagef("--from: %s is a directory", p)
	case fi.Size() > limit:
		return nil, Usagef("--from: %s is %s, above the --max-size limit of %s", p, format.Size(fi.Size()), format.Size(limit))
	}
	b, err := os.ReadFile(p)
	if err != nil {
		return nil, Usagef("--from: %v", err)
	}
	if isBinary(b) {
		return nil, Usagef("--from: %s looks like a binary file; hoist edit only opens text files", p)
	}
	return b, nil
}

// editTarget resolves the server path hoist edit writes and how plans show
// it. On a release target, shared paths resolve into shared/; files of a
// release are refused, because releases never change after a push.
func editTarget(t *config.Target, home, arg string) (p, rel string, err error) {
	p = path.Clean(RemoteDir(t.LiveRoot(), arg))
	if !t.IsReleases() {
		if r, ok := remote.Rel(t.LiveRoot(), p); ok {
			return p, r, nil
		}
		return p, p, nil
	}
	root := t.RemoteRoot
	if path.IsAbs(p) && !path.IsAbs(root) && home != "" {
		root = path.Join(home, root)
	}
	shared := remote.Join(root, meta.SharedDir)
	if r, ok := remote.Rel(remote.Join(root, meta.CurrentLink), p); ok {
		if !inShared(t.Shared, r) {
			return "", "", Usagef("%s belongs to the live release, and releases do not change after a push: change it in git and hoist push, or list it under shared", r)
		}
		return remote.Join(shared, r), meta.SharedDir + "/" + r, nil
	}
	if r, ok := remote.Rel(remote.Join(root, meta.ReleasesDir), p); ok && r != "." {
		return "", "", Usagef("%s lies inside a release folder; releases do not change after a push: change it in git and hoist push", p)
	}
	if r, ok := remote.Rel(shared, p); ok && r != "." {
		return p, meta.SharedDir + "/" + r, nil
	}
	if r, ok := remote.Rel(root, p); ok && r != meta.Dir && !strings.HasPrefix(r, meta.Dir+"/") {
		return "", "", Usagef("%s is part of the release layout hoist manages in %s; hoist edit changes shared paths (shared/)", p, root)
	}
	return p, p, nil
}

func (e *editSession) cleanup() {
	if !e.keep {
		_ = os.RemoveAll(e.dir)
	}
}

func (e *editSession) content() ([]byte, error) {
	_ = private.Ensure(e.file) // editors that save by renaming may widen it
	return os.ReadFile(e.file)
}

func (e *editSession) editorCmd() (*exec.Cmd, error) {
	cmd, err := editor.Command(e.file, e.a.RT.Getenv)
	if err != nil {
		return nil, Usage(err)
	}
	return cmd, nil
}

func (e *editSession) runEditor(ctx context.Context) error {
	cmd, err := e.editorCmd()
	if err != nil {
		return err
	}
	err = cmd.Run()
	if ctx.Err() != nil {
		e.a.emit(Fail{Lines: []string{"Aborted; nothing uploaded."}})
		return Silent(ExitAbort)
	}
	if err != nil {
		return failuref("editor %s: %w; nothing uploaded", filepath.Base(cmd.Path), err)
	}
	return nil
}

func (e *editSession) item(size int) deploy.Item {
	kind := gitdiff.Modified
	if !e.exists {
		kind = gitdiff.Added
	}
	return deploy.Item{Op: deploy.Upload, Kind: kind, Rel: e.rel, Local: e.file, Remote: e.remote, Size: int64(size)}
}

func (e *editSession) diff(content []byte) string {
	d, err := gitdiff.UnifiedDiff(e.rel+" (server)", e.orig, e.rel+" (edited)", content)
	if err != nil {
		return err.Error()
	}
	return d
}

func (e *editSession) trackedNote() string {
	return fmt.Sprintf("%s is tracked in git: until the working tree has the same content, a push of it stops as changed on the server", e.rel)
}

// prepareOp backs up the server file and checks it against the version that was edited.
func (e *editSession) prepareOp(ctx context.Context) (*op, error) {
	content, err := e.content()
	if err != nil {
		return nil, err
	}
	// Only the raw marker matters here (rollback compares it), so a damaged one does not block.
	_, raw, err := meta.Store{C: e.client, Root: e.sess.Target.MetaRoot()}.ReadMarker(ctx)
	if err != nil && raw == nil {
		return nil, err
	}
	o := e.a.newOp(fileSession(e.sess), e.client, deploy.KindEdit)
	o.spec.Uploads = []deploy.Item{e.item(len(content))}
	o.spec.Base = func(deploy.Item) (deploy.Expect, error) {
		if !e.exists {
			return deploy.ExpectAbsent(), nil
		}
		return deploy.ExpectContent(e.orig), nil
	}
	o.baseLabel = "when you started editing"
	o.spec.PrevMarker = raw
	o.spec.Conflicts = func(deploy.Item) bool { return !e.allowConflicts }
	if err := o.inspect(ctx, nil); err != nil {
		return nil, err
	}
	return o, nil
}

// driftExit explains a server change made while the file was being edited.
func (e *editSession) driftExit(diff string) error {
	e.keep = true
	e.a.emit(Message{Kind: MessageFail, Title: []string{e.remote + " changed on the server since you started editing"},
		Notes: []Note{muted("nothing was uploaded"),
			textNote("your edited copy is kept at " + e.file + " (readable only by you)"),
			muted("merge it into the current version with hoist edit, then delete " + e.dir)}})
	if diff != "" {
		e.a.emit(Diff{Text: diff})
	}
	return Silent(ExitDrift)
}

// conflictExit refuses an edited file with conflict markers and keeps it.
func (e *editSession) conflictExit(c deploy.ConflictFile) error {
	e.keep = true
	e.a.emit(Message{Kind: MessageFail, Title: []string{conflictTitle(1)}, Notes: append(conflictNotes(conflictFiles([]deploy.ConflictFile{c})),
		muted("nothing was uploaded"), textNote("your edited copy is kept at "+e.file+" (readable only by you)"),
		textNote("resolve the markers with hoist edit"+e.a.targetFlag(e.sess)+" "+e.arg+" --from "+e.file+", then delete "+e.dir), muted(allowConflictsHint))})
	return Silent(ExitUsage)
}

// offerWorkingTree asks to copy the uploaded content into the git working tree.
func (e *editSession) offerWorkingTree() {
	if e.local == "" {
		return
	}
	a := e.a
	ok, err := a.Ask.YesNo("Also write the new content to "+a.RelPath(e.local)+" in the working tree?", false)
	if err != nil || !ok {
		return
	}
	content, err := e.content()
	if err == nil {
		mode := os.FileMode(0o644)
		if fi, serr := os.Stat(e.local); serr == nil {
			mode = fi.Mode().Perm()
		}
		err = os.WriteFile(e.local, content, mode)
	}
	if err != nil {
		a.emit(Fail{Text: "write " + e.local + ": " + err.Error()})
		return
	}
	a.emit(Pass{Text: "wrote " + e.local})
}

// review shows the change, asks and uploads; "Edit again" reopens the
// editor. It returns a one-line result for hoist browse.
func (e *editSession) review(ctx context.Context, preconfirmed bool) (string, error) {
	a, t := e.a, e.sess.Target
	for {
		content, err := e.content()
		if err != nil {
			return "", Failure(err)
		}
		if e.exists && bytes.Equal(content, e.orig) {
			a.emit(Remark{Text: "No changes; nothing uploaded.", Gap: true})
			return "no changes", nil
		}
		add, del, _ := gitdiff.Count(e.orig, content)
		file := File{Path: e.rel, Change: Modified, Add: add, Del: del, Lines: true, Size: int64(len(content)),
			LineEndings: e.exists && eol.Only(e.orig, content)}
		if !e.exists {
			file.Change = Added
		}
		if !e.allowConflicts {
			file.Conflict = conflict.Line(content)
		}
		p := Plan{Title: "Edit", Meta: []string{e.remote}, Files: []File{file}, Diff: e.diff(content)}
		if e.local != "" {
			p.Notes = append(p.Notes, infoNote(e.trackedNote()))
		}
		a.emit(PlanCard{Plan: p, Asks: !preconfirmed})
		if preconfirmed {
			break
		}
		sel, ok, err := a.Ask.Review(ctx, Review{Verb: "Upload", Target: t.Name, Env: EnvLabel(t), Plan: p,
			WholeRelease: true, Alt: "Edit again", AltKey: "e", Ask: func(int, int, int64) string { return "Upload " + path.Base(e.remote) + " to " + t.Name + "?" }})
		if err != nil {
			return "", err
		}
		if !ok {
			return "", ErrCancelled
		}
		if !sel.Alt {
			break
		}
		if err := e.runEditor(ctx); err != nil {
			return "", err
		}
	}
	release, err := a.lockRun(ctx, e.sess, e.client, "edit")
	if err != nil {
		a.emit(Idle{})
		e.keep = true
		a.emit(Remark{Text: "your edited copy is kept at " + e.file})
		return "", a.lockedOut(nil, err)
	}
	defer release()
	a.emit(Busy{Text: "Backing up and checking " + e.remote})
	o, err := e.prepareOp(ctx)
	a.emit(Idle{})
	if err != nil {
		return "", Failure(err)
	}
	defer o.discard()
	if len(o.uploads()) == 0 {
		a.emit(Remark{Text: "The server already has this content; nothing uploaded.", Gap: true})
		return "server already up to date", nil
	}
	confirm := deploy.ConfirmInteractive // the review above asked
	if preconfirmed {
		confirm = deploy.ConfirmYes
	}
	appr, err := deploy.Authorize(o.prep, deploy.Request{Uploads: o.uploads(), Confirm: confirm})
	var de *deploy.DriftError
	if errors.As(err, &de) {
		return "", e.driftExit(o.diff(de.States[0]))
	}
	var ce *deploy.ConflictError
	if errors.As(err, &ce) {
		return "", e.conflictExit(ce.Files[0])
	}
	if err != nil {
		return "", Usage(err)
	}
	f := &flow{a: a, command: "edit", o: o, rep: a.newRunReport("edit", e.sess), verb: "Upload", prep: "to"}
	if err := f.execute(ctx, appr); err != nil {
		return "", err
	}
	e.offerWorkingTree()
	return fmt.Sprintf("Uploaded %s (backup %s)", e.rel, o.backupID()), nil
}

// browseEdit runs hoist edit from hoist browse, with the navigator suspended.
func (a *App) browseEdit(s *Session, c remote.Client) func(string) (string, error) {
	return func(p string) (string, error) {
		p = rootRel(c, s.Target.LiveRoot(), p)
		limit, _ := format.ParseSize(DefaultMaxEditSize)
		ctx := context.Background()
		pause := func(err error) (string, error) {
			var ee *ExitError
			if errors.As(err, &ee) && ee.Err != nil {
				a.emit(Fail{Text: ee.Err.Error()})
			}
			_, _ = a.Ask.Ask(ctx, "Press enter to return to hoist browse. ")
			if ee != nil && ee.Err == nil {
				return "", fmt.Errorf("%s: nothing uploaded (exit %d)", p, ee.Code)
			}
			return "", err
		}
		e, err := a.openEdit(ctx, s, c, p, limit, "")
		if err != nil {
			return pause(err)
		}
		defer e.cleanup()
		if err := e.runEditor(ctx); err != nil {
			return pause(err)
		}
		if content, err := e.content(); err != nil {
			return pause(Failure(err))
		} else if bytes.Equal(content, e.orig) {
			return "No changes to " + path.Base(p), nil
		}
		note, err := e.review(ctx, false)
		if err != nil {
			return pause(err)
		}
		return note, nil
	}
}
