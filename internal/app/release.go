package app

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/rasalas/hoist/internal/build"
	"github.com/rasalas/hoist/internal/config"
	"github.com/rasalas/hoist/internal/deploy"
	"github.com/rasalas/hoist/internal/gitdiff"
	"github.com/rasalas/hoist/internal/meta"
	"github.com/rasalas/hoist/internal/private"
	"github.com/rasalas/hoist/internal/remote"
	"github.com/rasalas/hoist/internal/task"
	"github.com/rasalas/hoist/internal/ui/format"
)

// Release targets (ADR 039): a push builds a new release folder from HEAD
// (plus the working tree with -u), or from the live release plus explicit
// paths, and switches current to it; a rollback switches back.

// releaseSource is the content of a new release before the build.
type releaseSource struct {
	ws      *build.Workspace
	items   []deploy.Item
	commit  string
	branch  string
	overlay deploy.Overlay
	partial bool
	// wsProject is the project root inside the checkout.
	wsProject string
}

func (s *releaseSource) close() {
	if s != nil && s.ws != nil {
		_ = s.ws.Close()
	}
}

// uncommitted reports whether the release carries content that is in no commit.
func (s *releaseSource) uncommitted() bool { return len(s.overlay) > 0 }

// hookSpecs are a release target's resolved tasks per hook.
type hookSpecs map[string][]task.Spec

func resolveHooks(t *config.Target, defs map[string]*config.Task) (hookSpecs, error) {
	out := hookSpecs{}
	for _, h := range []string{config.HookBuild, config.HookBeforeSwitch, config.HookAfterSwitch, config.HookAfterRollback} {
		specs, err := task.Resolve(t, defs, h)
		if err != nil {
			return nil, Usagef("target %s: %v", t.Name, err)
		}
		out[h] = specs
	}
	return out, nil
}

func taskRows(specs []task.Spec) []TaskRow {
	var out []TaskRow
	for _, s := range specs {
		out = append(out, TaskRow{Name: s.Name, Destructive: s.Destructive})
	}
	return out
}

// releaseDigest covers the settings that shape a release; --apply refuses a
// plan when they changed. Secret values never enter it, only names.
func releaseDigest(t *config.Target, hooks hookSpecs) string {
	type digest struct {
		Shared   []string
		Keep     int
		Public   string
		Cache    []string
		Include  []string
		EnvNames []string
		Hooks    hookSpecs
	}
	d := digest{Shared: t.Shared, Keep: t.Keep(), Public: t.PublicDir, Include: t.Include, Hooks: hooks}
	if b := t.Build; b != nil {
		d.Cache, d.Include = b.Cache, append(append([]string{}, t.Include...), b.Include...)
		d.EnvNames = slices.Sorted(maps.Keys(b.Env))
	}
	raw, _ := json.Marshal(d)
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// releaseSource collects the files of the new release before the build.
func (a *App) releaseSource(ctx context.Context, pl *planned) (*releaseSource, error) {
	if pl.repo == nil {
		return nil, Usagef("not a git repository: a release is built from a commit")
	}
	head := pl.head()
	if head == "" {
		return nil, Usagef("no commit yet: a release is built from HEAD")
	}
	src := &releaseSource{commit: head, branch: pl.repo.Branch(a.RT.Getenv), overlay: deploy.Overlay{}}
	if pl.pathsOnly() {
		return src, a.partialSource(pl, src)
	}
	cache, err := a.RT.cacheDir()
	if err != nil {
		return nil, Failure(fmt.Errorf("cache folder: %w", err))
	}
	a.emit(Busy{Text: "Checking out " + gitdiff.Short(head)})
	ws, err := build.Checkout(ctx, cache, pl.repo.Root, meta.NewRunID(), head, a.RT.now(), pl.repo.Archive)
	if err != nil {
		return nil, Failure(fmt.Errorf("check out %s: %w", gitdiff.Short(head), err))
	}
	src.ws = ws
	wsProject, ok := ws.Path(pl.repo.Root, pl.sess.Project.Root)
	if !ok {
		src.close()
		return nil, Usagef("the project %s lies outside its git repository", pl.sess.Project.Root)
	}
	src.wsProject = wsProject
	var dirty []string
	if pl.rf.Uncommitted || len(pl.pulled) > 0 {
		if dirty, err = dirtyDeployable(pl); err != nil {
			src.close()
			return nil, Failure(err)
		}
		if !pl.rf.Uncommitted {
			dirty = pl.pulledOnly(dirty) // a merge by hoist pull joins the release without -u (ADR 045)
		}
		if err := ws.Overlay(pl.repo.Root, dirty); err != nil {
			src.close()
			return nil, Failure(err)
		}
	}
	m, err := deploy.NewMapper(wsProject, pl.sess.Target)
	if err != nil {
		src.close()
		return nil, Usage(err)
	}
	all, err := m.All()
	if err != nil {
		src.close()
		return nil, Failure(err)
	}
	src.items = all.Uploads
	pl.plan.Skipped = all.Skipped
	for _, l := range ws.Unlinked {
		if rel, err := filepath.Rel(pl.mapper.LocalDir, filepath.Join(pl.repo.Root, filepath.FromSlash(l))); err == nil && !strings.HasPrefix(rel, "..") {
			pl.plan.Skipped = append(pl.plan.Skipped, deploy.Skip{Path: filepath.ToSlash(rel), Reason: "symbolic link"})
		}
	}
	inTree := map[string]bool{}
	for _, it := range src.items {
		inTree[it.Rel] = true
	}
	if t := pl.sess.Target; t.Build == nil || len(t.Build.Tasks) == 0 {
		// Without a build, include files come from the working tree.
		incl, err := pl.mapper.Includes(nil)
		if err != nil {
			src.close()
			return nil, Failure(err)
		}
		for _, it := range incl {
			if !inTree[it.Rel] {
				src.items = append(src.items, it)
			}
		}
	}
	for _, d := range dirty {
		abs := filepath.Join(ws.Root, filepath.FromSlash(d))
		rel, err := filepath.Rel(filepath.Join(wsProject, mustRel(pl.sess.Project.Root, pl.mapper.LocalDir)), abs)
		if err != nil {
			continue
		}
		rel = filepath.ToSlash(rel)
		if !inTree[rel] {
			continue
		}
		e, err := deploy.FileSum(abs)
		if err != nil {
			src.close()
			return nil, Failure(err)
		}
		src.overlay[rel] = e
	}
	return src, nil
}

func inShared(shared []string, rel string) bool {
	for _, s := range shared {
		p := strings.TrimSuffix(s, "/")
		if rel == p || strings.HasPrefix(rel, p+"/") {
			return true
		}
	}
	return false
}

// dirtyDeployable are the uncommitted paths (repository-relative) the target deploys.
func dirtyDeployable(pl *planned) ([]string, error) {
	all, err := pl.repo.Dirty()
	if err != nil {
		return nil, err
	}
	var out []string
	for _, d := range all {
		abs := filepath.Join(pl.repo.Root, filepath.FromSlash(d))
		if rel, err := filepath.Rel(pl.mapper.LocalDir, abs); err == nil && !strings.HasPrefix(rel, "..") && !pl.mapper.Excluded(abs, false) {
			out = append(out, d)
		}
	}
	return out, nil
}

// execBits gives release files the exec bit git records, since Windows
// keeps none; files git does not track (build output) get it from a #! line,
// as Git Bash decides.
func execBits(pl *planned) func(rel, local string) bool {
	modes, _ := pl.repo.Modes()
	prefix := filepath.ToSlash(mustRel(pl.repo.Root, pl.mapper.LocalDir))
	return func(rel, local string) bool {
		if m, ok := modes[path.Join(prefix, rel)]; ok {
			return m == gitdiff.ModeExecutable
		}
		f, err := os.Open(local)
		if err != nil {
			return false
		}
		defer f.Close()
		head := make([]byte, 2)
		n, _ := io.ReadFull(f, head)
		return string(head[:n]) == "#!"
	}
}

func mustRel(base, p string) string {
	r, err := filepath.Rel(base, p)
	if err != nil {
		return "."
	}
	return r
}

// partialSource takes the explicit paths from the working tree; the release
// copies the live one for everything else.
func (a *App) partialSource(pl *planned, src *releaseSource) error {
	p, err := pl.mapper.FromPaths(pl.localPaths())
	if err != nil {
		return Usage(err)
	}
	src.partial, src.items = true, p.Uploads
	pl.plan.Skipped = p.Skipped
	if pl.marker != nil && pl.repo.HasCommit(pl.marker.Commit) {
		src.commit = pl.marker.Commit
	}
	maps.Copy(src.overlay, pl.marker.OverlayEntries())
	blobs, err := pl.repo.OpenBlobs()
	if err != nil {
		return Failure(err)
	}
	defer blobs.Close()
	for _, it := range src.items {
		rel, err := filepath.Rel(pl.repo.Root, it.Local)
		if err != nil {
			continue
		}
		data, ok, err := blobs.Get(src.commit, filepath.ToSlash(rel))
		if err != nil {
			return Failure(err)
		}
		if ok && sameContent(it.Local, data) {
			delete(src.overlay, it.Rel)
			continue
		}
		if src.overlay[it.Rel], err = deploy.FileSum(it.Local); err != nil {
			return Failure(err)
		}
	}
	return nil
}

// taskRun runs the tasks of a release run and reports them as events.
type taskRun struct {
	a        *App
	red      *task.Redactor
	env      map[string]string
	hooks    hookSpecs
	logDir   func() string
	keep     bool // show the output after a success too
	internal func(ctx context.Context, s task.Spec, line func(string)) error
	results  []task.Result
	// agent runs php and artisan tasks on servers without a shell (ADR 052).
	agent *phpAgent
}

func (a *App) newTaskRun(hooks hookSpecs, env map[string]string, logDir func() string) *taskRun {
	return &taskRun{a: a, red: &task.Redactor{}, env: env, hooks: hooks, logDir: logDir}
}

// run runs the tasks of hook with ex in dir.
func (tr *taskRun) run(ctx context.Context, ex task.Executor, hook, dir string, extra map[string]string) []task.Result {
	specs := tr.hooks[hook]
	if len(specs) == 0 {
		return nil
	}
	env := maps.Clone(tr.env)
	maps.Copy(env, extra)
	specs = task.WithEnv(specs, env)
	r := task.Runner{Executor: ex, Dir: dir, Redactor: tr.red, Internal: tr.internal, On: func(e task.Event) {
		switch {
		case e.End != nil:
			tr.a.emit(TaskEnd{Index: e.Index, Total: e.Total, Result: *e.End, KeepOutput: tr.keep})
		case e.Line != "":
			tr.a.emit(TaskOutput{Spec: e.Spec, Line: e.Line})
		default:
			tr.a.emit(TaskStart{Index: e.Index, Total: e.Total, Spec: e.Spec})
		}
	}}
	if f := tr.openLog(hook); f != nil {
		defer f.Close()
		r.Log = f
	}
	res, _ := r.RunAll(ctx, specs)
	tr.results = append(tr.results, res...)
	return res
}

// openLog creates tasks/<hook>.log (owner-only) in the backup folder.
func (tr *taskRun) openLog(hook string) *os.File {
	if tr.logDir == nil {
		return nil
	}
	dir := tr.logDir()
	if dir == "" {
		return nil
	}
	dir = filepath.Join(dir, "tasks")
	if err := private.MkdirAll(dir); err != nil {
		return nil
	}
	f, err := private.OpenFile(filepath.Join(dir, hook+".log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY)
	if err != nil {
		return nil
	}
	return f
}

// releaseEnv are the variables every task of a release gets.
func releaseEnv(t *config.Target, commit, branch, id string) map[string]string {
	return map[string]string{"HOIST_COMMIT": commit, "HOIST_SHORT_COMMIT": gitdiff.Short(commit), "HOIST_BRANCH": branch,
		"HOIST_TARGET": t.Name, "HOIST_RELEASE_ID": id}
}

// localEnv is the environment build tasks start from.
func (rt *Runtime) localEnv() []string {
	if rt.LookupEnv == nil {
		return os.Environ()
	}
	var out []string
	for _, k := range []string{"PATH", "HOME", "USER", "TMPDIR", "LANG"} {
		if v, ok := rt.LookupEnv(k); ok {
			out = append(out, k+"="+v)
		}
	}
	return out
}

// buildFunc runs the build tasks in the checkout after confirmation and
// returns the release's files.
func (a *App) buildFunc(pl *planned, src *releaseSource, tr *taskRun, noCache bool) func(ctx context.Context) ([]deploy.Item, []task.Result, error) {
	t := pl.sess.Target
	return func(ctx context.Context) ([]deploy.Item, []task.Result, error) {
		ws := src.ws
		dir := filepath.Join(src.wsProject, mustRel(pl.sess.Project.Root, pl.mapper.LocalDir))
		b := t.Build
		if noCache {
			if err := ws.DropCaches(t.Name); err != nil {
				return nil, nil, err
			}
		} else if err := ws.RestoreCaches(t.Name, dir, b.Cache); err != nil {
			return nil, nil, fmt.Errorf("restore build caches: %w", err)
		}
		env := ws.CacheEnv(a.RT.Getenv)
		res := a.RT.newResolver(nil, func(string) {})
		for _, k := range slices.Sorted(maps.Keys(b.Env)) {
			v := b.Env[k]
			if config.IsSecretRef(v) {
				// Resolved only now, after confirmation; never written to disk.
				s, err := res.Lookup(ctx, v)
				if err != nil {
					return nil, nil, fmt.Errorf("build.env %s: %w", k, err)
				}
				tr.red.Add(s)
				v = s
			}
			env[k] = v
		}
		results := tr.run(ctx, task.LocalExecutor{Run: a.RT.RunLocal, BaseEnv: a.RT.localEnv()}, config.HookBuild, dir, env)
		if err := ws.SaveCaches(t.Name, dir, b.Cache); err != nil {
			a.emit(Warn{Text: "could not keep the build caches: " + err.Error(), Now: true})
		}
		for _, r := range results {
			if r.Status == task.Failed {
				return nil, results, fmt.Errorf("build task %s failed: %s", r.Name, r.Error)
			}
		}
		if ctx.Err() != nil {
			return nil, results, ctx.Err()
		}
		bt := *t
		bt.Include = append(append([]string{}, t.Include...), b.Include...)
		m, err := deploy.NewMapper(src.wsProject, &bt)
		if err != nil {
			return nil, results, err
		}
		all, err := m.All()
		if err != nil {
			return nil, results, err
		}
		return all.Uploads, results, nil
	}
}

// remoteTasks runs a hook's tasks on the server: over SSH, or through the
// run's PHP agent on servers without a shell.
func (tr *taskRun) remoteTasks(c remote.Client) func(ctx context.Context, hook, dir string) []task.Result {
	return func(ctx context.Context, hook, dir string) []task.Result {
		if sc, ok := remote.AsShell(c); ok {
			return tr.run(ctx, task.SSHExecutor{C: sc}, hook, dir, nil)
		}
		return tr.run(ctx, task.PHPExecutor{Agent: tr.agent}, hook, dir, nil)
	}
}

// useAgent lets the run's PHP agent run its tasks, opcache:reset included.
func (tr *taskRun) useAgent(p *phpAgent) {
	if p == nil {
		return
	}
	tr.agent = p
	internal := tr.internal
	tr.internal = func(ctx context.Context, sp task.Spec, line func(string)) error {
		if sp.Name == "opcache:reset" {
			return p.opcache(ctx, sp, line)
		}
		return internal(ctx, sp, line)
	}
}

// internalTask runs the built-in tasks hoist runs itself: doctor, and
// opcache:reset without opcache_reset.
func (a *App) internalTask(s *Session, c remote.Client) func(ctx context.Context, sp task.Spec, line func(string)) error {
	return func(ctx context.Context, sp task.Spec, line func(string)) error {
		switch sp.Name {
		case "doctor":
			return a.doctorTask(ctx, s, c, line)
		case "opcache:reset":
			return a.opcacheTask(ctx, s, c, sp, line)
		}
		return fmt.Errorf("task %s has no command", sp.Name)
	}
}

// doctorTask is the built-in task doctor: hoist fetches the risky files of
// the web root through url.
func (a *App) doctorTask(ctx context.Context, s *Session, c remote.Client, line func(string)) error {
	m, err := deploy.NewMapper(s.Project.Root, s.Target)
	if err != nil {
		return err
	}
	base, err := url.Parse(s.Target.SiteURL)
	if err != nil {
		return err
	}
	checks, _, _, _, err := a.doctorChecks(ctx, s, c, m, base, meta.State{})
	if err != nil {
		return err
	}
	exposed := 0
	for _, ch := range checks {
		line(ch.Result + "  " + ch.Path + "  " + ch.Note)
		if ch.Result == "exposed" {
			exposed++
		}
	}
	if exposed > 0 {
		return fmt.Errorf("%d %s served publicly", exposed, plural(exposed, "file is", "files are"))
	}
	line(fmt.Sprintf("nothing exposed (%d checked)", len(checks)))
	return nil
}

// releaseStatus describes the live release for the target card.
func releaseStatus(rs *deploy.ReleaseState) []Note {
	if rs == nil {
		return nil
	}
	if rs.Current == "" {
		return []Note{muted("no release yet")}
	}
	n := muted("live release " + rs.Current)
	if r := rs.Record; r != nil && r.Uncommitted {
		what := "live release " + rs.Current + " + " + fmt.Sprintf("%d uncommitted %s", len(r.Overlay), plural(len(r.Overlay), "file"))
		if r.User != "" {
			what += " (by " + r.User + ")"
		}
		n = warnNote(what)
	}
	return []Note{n}
}

// releaseFailure explains why a release run cannot start.
func (a *App) releaseFailure(rep *RunReport, t *config.Target, err error) error {
	var cd *deploy.CurrentDirError
	var ms *deploy.MissingSharedError
	switch {
	case errors.As(err, &cd):
		a.emit(Message{Kind: MessageFail, Title: []string{cd.Path + " is a folder, not a link to a release"}, Notes: []Note{
			muted("the site was deployed in place there; hoist changed nothing"),
			textNote("either deploy releases to a new remote_root and set docroot = \"" + t.RemoteRoot + "\": hoist docroot then links this folder to the live release,"),
			textNote("or keep deploying in place: strategy = \"filephase\" on target " + t.Name)}})
		rep.Result = "error"
		rep.Error = err.Error()
		return a.done(rep, Silent(ExitUsage))
	case errors.As(err, &ms):
		var notes []Note
		for _, p := range ms.Paths {
			notes = append(notes, badNote(remote.Join(t.SharedRoot(), p)))
		}
		notes = append(notes, muted("nothing was uploaded; create them on the server first, e.g. hoist edit "+ms.Paths[0]+" --from "+ms.Paths[0]+".example"))
		a.emit(Message{Kind: MessageFail, Title: []string{err.Error()}, Notes: notes})
		rep.Result = "error"
		rep.Error = err.Error()
		return a.done(rep, Silent(ExitUsage))
	}
	return a.fail(rep, Failure(err))
}

// releasePlan is the plan card of a release run.
func releasePlanCard(title string, info *ReleaseInfo, meta []string) Plan {
	return Plan{Title: title, Meta: meta, Release: info}
}

// pushRelease builds and switches to a new release (push on a release target).
func (a *App) pushRelease(ctx context.Context, pl *planned, po PushOptions, saved *SavedPlan) error {
	t := pl.sess.Target
	if pl.rf.Since != "" && pl.rf.Since != "remote" || pl.rf.SinceDate != "" {
		return Usagef("a release always holds HEAD and the plan compares it with the live release; --since and --since-date do not apply to target %s", t.Name)
	}
	hooks, err := resolveHooks(t, pl.sess.Project.Tasks)
	if err != nil {
		return err
	}
	if saved != nil && (saved.Strategy != deploy.ReleasesName || saved.ConfigDigest != releaseDigest(t, hooks)) {
		return saved.stale("the release settings or tasks of %s changed", t.Name)
	}
	rep := a.newRunReport("push", pl.sess)
	rep.PlanReport = pl.report("push")
	a.header("push", pl.sess)
	c, err := a.connect(ctx, t, po.TrustHost)
	if err != nil {
		return a.fail(rep, Failure(err))
	}
	defer c.Close()
	if !po.Plan {
		release, err := a.lockRun(ctx, pl.sess, c, "push")
		if err != nil {
			a.emit(Idle{})
			a.targetCard(pl.sess, c.status())
			return a.lockedOut(rep, err)
		}
		defer release()
	}
	a.emit(Busy{Text: "Reading the deploy marker"})
	if err := pl.readMarker(ctx, c); err != nil {
		a.emit(Idle{})
		return a.fail(rep, Failure(err))
	}
	if saved != nil && deploy.MarkerSum(pl.markerRaw) != saved.Marker {
		a.emit(Idle{})
		a.targetCard(pl.sess, c.status())
		return a.planDrifted(rep, saved, "the deploy marker changed")
	}
	if err := pl.loadPulled(); err != nil {
		a.emit(Idle{})
		return a.fail(rep, Failure(err))
	}
	src, err := a.releaseSource(ctx, pl)
	if err != nil {
		a.emit(Idle{})
		return a.fail(rep, err)
	}
	defer src.close()
	now := a.RT.now().UTC().Truncate(time.Second)
	id := meta.NewReleaseID(now, src.commit, src.uncommitted())
	o := a.newOp(pl.sess, c, deploy.KindDeploy)
	o.spec.Uploads = src.items
	o.spec.PrevMarker = pl.markerRaw
	o.spec.Commit = src.commit
	o.spec.Pulled, o.spec.PulledCopy = pulledSums(pl.pulled), a.pulls(pl.sess.Project.Root).Copy
	o.kept = keptPaths(pl.pulled)
	o.baseLabel = "live release"
	blobs, err := pl.repo.OpenBlobs()
	if err != nil {
		a.emit(Idle{})
		return a.fail(rep, Failure(err))
	}
	defer blobs.Close()
	// Only for files edited in current/: was it more than their line endings?
	o.spec.Base, _ = pl.baseFunc(blobs)
	tr := a.newTaskRun(hooks, releaseEnv(t, src.commit, src.branch, id), o.backupDir)
	tr.internal = a.internalTask(pl.sess, c)
	o.agent = needsAgent(hooks[config.HookBeforeSwitch], hooks[config.HookAfterSwitch])
	rp := &deploy.ReleasePlan{ID: id, Partial: src.partial, Shared: t.Shared, Keep: t.Keep(), Tasks: tr.remoteTasks(c),
		Record: meta.ReleaseRecord{Commit: src.commit, Branch: src.branch, Uncommitted: src.uncommitted(), Overlay: slices.Sorted(maps.Keys(src.overlay)),
			CreatedAt: now, User: a.localUser(), HoistVersion: a.RT.Version, Target: t.Name}}
	if !src.partial && len(hooks[config.HookBuild]) > 0 {
		rp.Build = a.buildFunc(pl, src, tr, po.NoCache)
	}
	if runtime.GOOS == "windows" {
		rp.Executable = execBits(pl)
	}
	o.spec.Release = rp
	o.spec.DeleteLimit = releaseDeleteLimit(pl)
	o.spec.Conflicts = pl.checkConflicts
	o.spec.Marker = func(in deploy.MarkerInput) ([]byte, bool) {
		m := &meta.Marker{Schema: meta.MarkerSchema, Commit: src.commit, Branch: src.branch, DeployedAt: a.RT.now().UTC().Truncate(time.Second),
			User: a.localUser(), HoistVersion: a.RT.Version, Target: t.Name, Backup: in.BackupID, Release: id}
		m.SetOverlay(src.overlay)
		return m.Encode(), false
	}
	if err := o.inspect(ctx, a.checkProgress); err != nil {
		a.emit(Idle{})
		a.targetCard(pl.sess, c.status())
		return a.releaseFailure(rep, t, err)
	}
	defer o.discard()
	defer func() {
		if !src.partial && rep.Result == string(deploy.Complete) {
			a.clearPulled(pl) // current holds the new release now
		} else {
			a.settlePulled(pl, o, rep.Files)
		}
	}()
	a.emit(Idle{})
	rs := o.prep.Release()
	a.targetCard(pl.sess, append(append(c.status(), releaseStatus(rs)...), a.foreignLock(pl.state.Lock)...))
	if src.partial && rs.Current == "" {
		return a.done(rep, Usagef("there is no live release to add files to; push the whole release first (without paths)"))
	}
	rep.Release, rep.PreviousRelease = id, rs.Current
	rep.MarkerChecked, rep.Marker = pl.markerRead, pl.marker
	rep.Uploads, rep.Deletes, rep.Skipped = o.uploads(), o.deletes(), pl.plan.Skipped
	rep.Base = &Base{Mode: "release", Head: src.commit}
	if rs.Record != nil {
		rep.Base.Commit = rs.Record.Commit
	}
	rep.Backup = o.backupID()
	for _, it := range o.identical() {
		rep.Identical = append(rep.Identical, it.Rel)
	}
	info := &ReleaseInfo{ID: id, Current: rs.Current, Partial: src.partial, Shared: t.Shared,
		Before: taskRows(hooks[config.HookBeforeSwitch]), After: taskRows(hooks[config.HookAfterSwitch])}
	if rp.Build != nil {
		info.Build = taskRows(hooks[config.HookBuild])
	}
	// The target card names the live release; the title keeps to the new one.
	metaLine := []string{id}
	switch {
	case rs.Current == "":
		metaLine = append(metaLine, "first release")
	case src.partial:
		metaLine = append(metaLine, "live release + explicit paths")
	}
	f := &flow{a: a, command: "push", pl: pl, o: o, rep: rep, verb: "Deploy", prep: "to", armed: true, force: po.Force, allowRisky: po.AllowRisky, allowMassDelete: po.AllowMassDelete,
		allowConflicts: po.AllowConflicts, committed: func(rel string) bool { _, ok := src.overlay[rel]; return !ok },
		yes: po.Yes && !t.IsLive(), showDiff: po.ShowDiff, whole: true,
		plan: releasePlanCard("Release", info, metaLine)}
	f.plan.Summary = true
	f.plan.Notes = releaseNotes(pl, o, src, rs)
	f.ask = func(int, int, int64) string { return "Deploy release " + id + " to " + t.Name + "?" }
	f.extra = 1
	digest := releaseDigest(t, hooks)
	f.saved = func(sp *SavedPlan) {
		sp.Strategy, sp.ConfigDigest = deploy.ReleasesName, digest
		if !src.partial {
			sp.Head = src.commit
		}
	}
	if saved != nil {
		return saved.apply(ctx, f)
	}
	if len(o.uploads())+len(o.deletes()) == 0 && !rs.Dirty() && rs.Current != "" && !src.uncommitted() && rp.Build == nil {
		f.plan.Empty = "Nothing to hoist: release " + rs.Current + " already holds these files."
		f.printPlan()
		rep.Result, rep.Release = "nothing", rs.Current
		return a.done(rep, nil)
	}
	if rs.Dirty() && !f.force {
		if err := f.replaceDirty(rs); err != nil {
			return a.done(rep, err)
		}
	}
	if po.Plan {
		return f.savePlan(pl)
	}
	appr, err := f.confirm(ctx)
	if err != nil {
		return a.done(rep, err)
	}
	return f.execute(ctx, appr)
}

// releaseNotes are the lines below a release plan.
func releaseNotes(pl *planned, o *op, src *releaseSource, rs *deploy.ReleaseState) []Note {
	var notes []Note
	n := 0
	for _, it := range o.identical() {
		if !inShared(pl.sess.Target.Shared, it.Rel) {
			n++
		}
	}
	if n > 0 && rs.Current != "" {
		notes = append(notes, muted(fmt.Sprintf("%d %s unchanged from release %s", n, plural(n, "file"), rs.Current)))
	}
	if rs.SumsNote != "" {
		notes = append(notes, warnNote(rs.SumsNote))
	}
	if n := len(src.overlay); n > 0 {
		notes = append(notes, warnNote(fmt.Sprintf("%d uncommitted %s in this release (-wip)", n, plural(n, "file"))))
	}
	if !src.partial && !pl.rf.Uncommitted && pl.repo != nil {
		if dirty, err := dirtyDeployable(pl); err == nil && len(dirty) > len(pl.pulledOnly(dirty)) {
			n := len(dirty) - len(pl.pulledOnly(dirty))
			notes = append(notes, muted(fmt.Sprintf("%d uncommitted %s not in this release (--uncommitted includes them)", n, plural(n, "file"))))
		}
	}
	if src.partial && pl.sess.Target.Build != nil && len(pl.sess.Target.Build.Tasks) > 0 {
		notes = append(notes, muted("a partial push does not build; the release keeps the live release's build output"))
	}
	for _, d := range rs.MissingShared {
		notes = append(notes, infoNote("creates the shared folder shared/"+d+"/"))
	}
	sk := pl.plan.Skipped
	for i, s := range sk {
		if i == 5 {
			notes = append(notes, muted(fmt.Sprintf("and %d more skipped", len(sk)-5)))
			break
		}
		notes = append(notes, muted("skipped "+s.Path+" ("+s.Reason+")"))
	}
	return notes
}

// replaceDirty asks before a release with uncommitted changes is replaced,
// like drift: without a person it stops (exit 3) unless --force.
func (f *flow) replaceDirty(rs *deploy.ReleaseState) error {
	r := rs.Record
	who := ""
	if r.User != "" {
		who = " by " + r.User
	}
	what := fmt.Sprintf("live release %s carries %d uncommitted %s%s", rs.Current, len(r.Overlay), plural(len(r.Overlay), "file"), who)
	if !f.yes && f.a.asks() {
		f.a.emit(Message{Kind: MessageWarn, Title: []string{"The " + what}, Notes: overlayList(r.Overlay)})
		ok, err := f.a.Ask.YesNo("Replace it with release "+f.plan.Release.ID+"?", false)
		switch {
		case err == nil && ok:
			return nil
		case err == nil:
			return ErrCancelled
		case !errors.Is(err, ErrNoPerson):
			return err
		}
	}
	f.rep.Result = "drift"
	f.rep.Drift = append(f.rep.Drift, Drift{Path: meta.CurrentLink, Reason: what})
	f.a.emit(Message{Kind: MessageFail, Title: []string{"The " + what}, Notes: append(overlayList(r.Overlay),
		muted("nothing was changed; --force replaces it"))})
	return Silent(ExitDrift)
}

func overlayList(paths []string) []Note {
	var notes []Note
	for i, p := range paths {
		if i == 5 {
			notes = append(notes, muted(fmt.Sprintf("and %d more", len(paths)-5)))
			break
		}
		notes = append(notes, muted(p))
	}
	return notes
}

// rollbackRelease switches a release target back to an earlier release.
// It reads the server, so it works without a local backup.
func (a *App) rollbackRelease(ctx context.Context, p *config.Project, t *config.Target, ro RollbackOptions, saved *SavedPlan) error {
	backups := deploy.Backups{Dir: filepath.Join(p.Root, config.BackupsDir)}
	var m *deploy.Manifest
	arg := ro.Backup
	if arg != "" && !meta.IsReleaseID(arg) {
		var err error
		if m, err = backups.Load(arg); err != nil {
			return Usage(err)
		}
		if m.Strategy != deploy.ReleasesName {
			return Usagef("backup %s was not made by a release push; pass a release id", m.ID)
		}
		if m.Target != t.Name {
			return Usagef("backup %s belongs to target %q, not %q", m.ID, m.Target, t.Name)
		}
		if m.State == deploy.StateUnchanged || m.Release == "" {
			return Usagef("backup %s: that run left the server unchanged; nothing to roll back", m.ID)
		}
		if m.RolledBackBy != "" && !ro.Force {
			return Usagef("backup %s was already rolled back by %s (pass --force to apply it again)", m.ID, m.RolledBackBy)
		}
		rp, err := deploy.Releases{}.PlanRollback(m, "")
		if err != nil {
			return Usage(err)
		}
		arg = rp.Release
	}
	if saved != nil {
		arg = saved.Release
	}
	if ro.DryRun {
		return Usagef("a release rollback reads the server; use --plan to see it without changing anything")
	}
	hooks, err := resolveHooks(t, p.Tasks)
	if err != nil {
		return err
	}
	if saved != nil {
		if err := saved.checkTarget(t); err != nil {
			return err
		}
		if saved.Strategy != deploy.ReleasesName || saved.ConfigDigest != releaseDigest(t, hooks) {
			return saved.stale("the release settings or tasks of %s changed", t.Name)
		}
	} else if err := a.confirmable("rollback", t.IsLive(), ro.Yes, ro.Plan, a.asks()); err != nil {
		return err
	}
	s := &Session{Project: p, Target: t, Strategy: deploy.Releases{}}
	rep := a.newRunReport("rollback", s)
	a.header("rollback", s)
	defer a.emit(Idle{})
	c, err := a.connect(ctx, t, ro.TrustHost)
	if err != nil {
		return a.fail(rep, Failure(err))
	}
	defer c.Close()
	if !ro.Plan {
		release, err := a.lockRun(ctx, s, c, "rollback")
		if err != nil {
			a.emit(Idle{})
			a.targetCard(s, c.status())
			return a.lockedOut(rep, err)
		}
		defer release()
	}
	a.emit(Busy{Text: "Reading the releases"})
	store := meta.Store{C: c, Root: t.MetaRoot()}
	st, err := store.ReadState(ctx)
	if err == nil && st.MarkerErr != nil {
		err = st.MarkerErr
	}
	if err != nil {
		return a.fail(rep, Failure(err))
	}
	rep.MarkerChecked, rep.Marker = true, st.Marker
	cur, ids, err := deploy.ReadLive(ctx, c, t.MetaRoot())
	if err != nil {
		a.emit(Idle{})
		a.targetCard(s, c.status())
		return a.releaseFailure(rep, t, err)
	}
	if cur == "" {
		return a.fail(rep, Usagef("no release is live on %s; there is nothing to roll back", t.Name))
	}
	var curRec *meta.ReleaseRecord
	if r, _, err := store.ReadRelease(ctx, cur); err == nil {
		curRec = r
	}
	if m != nil && m.Release != cur && !ro.Force {
		a.emit(Idle{})
		a.targetCard(s, c.status())
		rep.Result = "drift"
		a.emit(Fail{Text: fmt.Sprintf("backup %s deployed release %s, but release %s is live now.", m.ID, m.Release, cur),
			Lines: []string{"Someone deployed after it. Pass the release id to switch to, or --force."}})
		return a.done(rep, Silent(ExitDrift))
	}
	if m == nil && arg == "" {
		// The newest release push, if it put cur live, knows its marker.
		if l, err := backups.Latest(t.Name); err == nil && l.Strategy == deploy.ReleasesName && l.Release == cur && l.RolledBackBy == "" {
			m = l
			arg = l.PreviousRelease
		}
	}
	target := arg
	if target == "" {
		target = previousRelease(curRec, cur, ids)
		if target == "" {
			return a.fail(rep, Usagef("release %s is the oldest on %s; there is no earlier release to switch to", cur, t.Name))
		}
	}
	trec, _, err := store.ReadRelease(ctx, target)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			err = fmt.Errorf("release %s is not on %s", target, t.Name)
		}
		return a.fail(rep, Usage(err))
	}
	rep.Release, rep.PreviousRelease = target, cur
	ups, dels, err := releaseDiff(ctx, store, t, cur, target)
	if err != nil {
		return a.fail(rep, Failure(err))
	}
	for i := range ups[:min(len(ups), 200)] {
		if e, err := c.Stat(ctx, remote.Join(meta.ReleasePath(t.RemoteRoot, target), ups[i].Rel)); err == nil {
			ups[i].Size = e.Size
		}
	}
	o := a.newOp(s, c, deploy.KindRollback)
	o.spec.Uploads, o.spec.Deletes, o.spec.PrevMarker = ups, dels, st.MarkerRaw
	o.spec.Commit = trec.Commit
	if m != nil {
		o.spec.RollsBack = m.ID
	}
	tr := a.newTaskRun(hooks, releaseEnv(t, trec.Commit, trec.Branch, target), o.backupDir)
	tr.internal = a.internalTask(s, c)
	o.agent = needsAgent(hooks[config.HookAfterRollback])
	o.spec.Release = &deploy.ReleasePlan{SwitchTo: target, Shared: t.Shared, Keep: t.Keep(), Tasks: tr.remoteTasks(c)}
	marker := releaseMarker(trec, m, a.RT.now())
	o.spec.Marker = func(deploy.MarkerInput) ([]byte, bool) { return marker, false }
	if err := o.inspect(ctx, nil); err != nil {
		a.emit(Idle{})
		a.targetCard(s, c.status())
		return a.releaseFailure(rep, t, err)
	}
	defer o.discard()
	a.emit(Idle{})
	a.targetCard(s, append(append(c.status(), releaseStatus(o.prep.Release())...), a.foreignLock(st.Lock)...))
	rep.Backup = o.backupID()
	info := &ReleaseInfo{ID: target, Current: cur, Rollback: true, After: taskRows(hooks[config.HookAfterRollback])}
	metaLine := []string{"back to " + target}
	f := &flow{a: a, command: "rollback", o: o, rep: rep, verb: "Roll back", prep: "on", armed: true, force: ro.Force,
		yes: ro.Yes && !t.IsLive(), showDiff: ro.ShowDiff, whole: true, extra: 1,
		plan: releasePlanCard("Rollback", info, metaLine)}
	f.plan.Notes = append(f.plan.Notes, muted("release "+cur+" stays on the server; hoist rollback "+cur+" switches back to it"))
	f.ask = func(int, int, int64) string { return "Switch " + t.Name + " back to release " + target + "?" }
	digest := releaseDigest(t, hooks)
	f.saved = func(sp *SavedPlan) { sp.Strategy, sp.ConfigDigest, sp.Release = deploy.ReleasesName, digest, target }
	if saved != nil {
		err := saved.apply(ctx, f)
		if m != nil && o.prep.Kept() {
			a.markRolledBack(o, m)
		}
		return err
	}
	if ro.Plan {
		return f.savePlan(nil)
	}
	appr, err := f.confirm(ctx)
	if err != nil {
		return a.done(rep, err)
	}
	err = f.execute(ctx, appr)
	if m != nil && o.prep.Kept() {
		a.markRolledBack(o, m)
	}
	return err
}

// previousRelease is the release before cur: the one its record names, or
// the newest older folder.
func previousRelease(rec *meta.ReleaseRecord, cur string, ids []string) string {
	if rec != nil && rec.Previous != "" && slices.Contains(ids, rec.Previous) {
		return rec.Previous
	}
	prev := ""
	for _, id := range ids {
		if id < cur {
			prev = id
		}
	}
	return prev
}

// releaseDiff lists what switching from cur to target changes, for the plan rows.
func releaseDiff(ctx context.Context, store meta.Store, t *config.Target, cur, target string) (ups, dels []deploy.Item, err error) {
	from, err := store.ReadReleaseSums(ctx, cur)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, nil, err
	}
	to, err := store.ReadReleaseSums(ctx, target)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, nil, err
	}
	live := t.LiveRoot()
	for _, rel := range slices.Sorted(maps.Keys(to)) {
		sum, had := from[rel]
		if had && sum == to[rel] {
			continue
		}
		kind := gitdiff.Modified
		if !had {
			kind = gitdiff.Added
		}
		ups = append(ups, deploy.Item{Op: deploy.Upload, Kind: kind, Rel: rel, Remote: remote.Join(live, rel)})
	}
	for _, rel := range slices.Sorted(maps.Keys(from)) {
		if _, ok := to[rel]; !ok {
			dels = append(dels, deploy.Item{Op: deploy.Delete, Kind: gitdiff.Deleted, Rel: rel, Remote: remote.Join(live, rel)})
		}
	}
	return ups, dels, nil
}

// releaseMarker is the deploy marker after switching back to rec: the one
// the push of rec wrote when the backup has it, else one made from the record.
func releaseMarker(rec *meta.ReleaseRecord, m *deploy.Manifest, now time.Time) []byte {
	if m != nil && m.HadMarker {
		if pm, err := meta.ParseMarker(m.PreviousMarker); err == nil && pm.Release == rec.ID {
			return []byte(m.PreviousMarker)
		}
	}
	mk := &meta.Marker{Schema: meta.MarkerSchema, Commit: rec.Commit, Branch: rec.Branch, DeployedAt: now.UTC().Truncate(time.Second),
		User: rec.User, HoistVersion: rec.HoistVersion, Target: rec.Target, Backup: rec.Backup, Release: rec.ID, Uncommitted: rec.Uncommitted}
	mk.Overlay = rec.Overlay
	return mk.Encode()
}

// releaseResult reports the card that ends a release push or rollback.
func (f *flow) releaseResult(ctx context.Context, out deploy.Outcome) {
	o, rp := f.o, f.o.spec.Release
	id := rp.ID
	if rp.SwitchTo != "" {
		id = rp.SwitchTo
	}
	notes := taskNotes(out.Tasks)
	for _, w := range out.Warnings {
		notes = append(notes, warnNote(w))
	}
	took := " in " + format.Duration(out.Took)
	undo := ""
	if out.PreviousRelease != "" {
		undo = "hoist rollback " + out.PreviousRelease
	}
	switch out.State {
	case deploy.Complete:
		title := "Release " + id + " is live" + took
		if rp.SwitchTo != "" {
			title = "Switched back to release " + id + took
		}
		if undo != "" {
			notes = append(notes, muted("undo with "+undo))
		}
		f.a.emit(Message{Kind: MessageOK, Title: []string{title}, Notes: notes})
	case deploy.TaskFailed:
		if undo != "" {
			notes = append(notes, textNote("fix the cause and push again, or "+undo+" switches back"))
		}
		f.a.emit(Message{Kind: MessageFail, Title: []string{"Release " + id + " is live, but " + failedName(out.Tasks) + " failed"}, Notes: notes})
	case deploy.MarkerFailed:
		notes = append(notes, muted("the next --since remote uses the previous marker"))
		f.a.emit(Message{Kind: MessageWarn, Title: []string{"Release " + id + " is live, but the deploy marker was not written: " + errText(out.Err)}, Notes: notes})
	case deploy.Unchanged:
		title := "Failed: " + errText(out.Err)
		if ctx.Err() != nil {
			title = "Stopped"
		}
		what := "the live release was not touched"
		if out.PreviousRelease == "" {
			what = "no release went live"
		}
		notes = append(notes, muted(what+"; the new release folder was removed"))
		if rp.SwitchTo != "" {
			notes = notes[:len(notes)-1]
			notes = append(notes, muted("current still points at release "+out.PreviousRelease))
		}
		f.a.emit(Message{Kind: MessageFail, Title: []string{title}, Notes: notes})
	default:
		notes = append(notes, textNote("current may point at a release in an unknown state; see "+o.relBackup()))
		f.a.emit(Message{Kind: MessageFail, Title: []string{"Server in a mixed state: " + errText(out.Err)}, Notes: notes})
	}
}

// fileHooks runs the tasks of a file-phase target over SSH around the swap
// (ADR 040); nil when the target has none for these hooks.
func (a *App) fileHooks(s *Session, c remote.Client, o *op, before, after, commit, branch string) (*deploy.Hooks, error) {
	t := s.Target
	// Release targets run their hooks around a switch, never around single files.
	if t.Tasks == nil || t.IsReleases() || deploy.IsWholeRelease(s.Strategy) {
		return nil, nil
	}
	hooks, err := resolveHooks(t, s.Project.Tasks)
	if err != nil {
		return nil, err
	}
	if len(hooks[before]) == 0 && len(hooks[after]) == 0 {
		return nil, nil
	}
	if len(hooks[before]) == 0 {
		before = ""
	}
	if len(hooks[after]) == 0 {
		after = ""
	}
	o.tasks = &ReleaseInfo{Before: taskRows(hooks[before]), After: taskRows(hooks[after]), Rollback: after == config.HookAfterRollback}
	tr := a.newTaskRun(hooks, releaseEnv(t, commit, branch, ""), o.backupDir)
	tr.internal = a.internalTask(s, c)
	var setup *deploy.Setup
	if t.AgentTasks() {
		// One agent for the run, started before the swap (ADR 052).
		ag := a.newPHPAgent(s, c, append(append([]task.Spec{}, hooks[before]...), hooks[after]...))
		tr.useAgent(ag)
		setup = ag.setup()
	}
	o.agent = needsAgent(hooks[before], hooks[after])
	run := tr.remoteTasks(c)
	dir := t.LiveRoot()
	return &deploy.Hooks{Before: before, After: after, Setup: setup, Run: func(ctx context.Context, hook string) []task.Result { return run(ctx, hook, dir) }}, nil
}

// taskNotes lists the tasks of a run that did not simply succeed.
func taskNotes(rs []task.Result) []Note {
	var notes []Note
	for _, t := range rs {
		switch t.Status {
		case task.Failed:
			notes = append(notes, badNote(t.Name+" failed: "+t.Error))
		case task.Warned:
			notes = append(notes, warnNote(t.Name+" failed (on_failure = \"warn\"): "+t.Error))
		case task.Skipped:
			notes = append(notes, muted(t.Name+" skipped"))
		}
	}
	return notes
}

func failedName(rs []task.Result) string {
	for _, t := range rs {
		if t.Status == task.Failed {
			return t.Name
		}
	}
	return "a task"
}
