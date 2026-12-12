package deploy

import (
	"archive/tar"
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync/atomic"
	"time"

	"github.com/rasalas/hoist/internal/meta"
	"github.com/rasalas/hoist/internal/remote"
	"github.com/rasalas/hoist/internal/task"
)

// ReleasesName names the strategy of release targets (ADR 039).
const ReleasesName = "releases"

// Releases builds a new release folder next to the live one and switches
// the current link to it at once; it runs the target's tasks around the
// switch. It needs a shell on the server (protocol ssh).
type Releases struct{}

func (Releases) Name() string       { return ReleasesName }
func (Releases) WholeRelease() bool { return true }

// ReleasePlan is the release a run builds (ID) or switches back to (SwitchTo).
type ReleasePlan struct {
	ID       string
	SwitchTo string
	// Partial builds the release from the live one plus the selected uploads.
	Partial bool
	// Shared are the target's shared paths; a trailing / marks a folder.
	Shared []string
	Keep   int
	// Record is the release record to write; state, times, previous and base are filled in.
	Record meta.ReleaseRecord
	// Build runs the build after confirmation and returns the release's
	// files; nil means the prepared uploads and identical files are the release.
	Build func(ctx context.Context) ([]Item, []task.Result, error)
	// Tasks runs the tasks of a hook in dir on the server; nil runs none.
	Tasks func(ctx context.Context, hook, dir string) []task.Result
	// Executable decides a file's exec bit where the local file system has
	// none (Windows); nil reads it from the file's mode.
	Executable func(rel, local string) bool
}

// ReleaseState is what Prepare found on the server.
type ReleaseState struct {
	Current string              // the release current points at, "" before the first
	Record  *meta.ReleaseRecord // its record, nil when missing or damaged
	// Sums are the live release's checksums; nil when they could not be read (SumsNote says why).
	Sums     map[string]string
	SumsNote string
	// Hot are live files that differ from Sums: edited on the server.
	Hot []string
	// Releases are the release folders on the server, oldest first.
	Releases []string
	// MissingShared are shared folders the run creates.
	MissingShared []string
	Tools         Tools
	// Target is the record of the release a rollback switches to.
	Target *meta.ReleaseRecord
	// hotSums are the actual checksums of Hot files.
	hotSums map[string]string
}

// Dirty reports whether the live release holds uncommitted changes.
func (rs *ReleaseState) Dirty() bool {
	return rs != nil && rs.Record != nil && rs.Record.Uncommitted
}

// Tools are the commands the server offers, probed once per run.
type Tools struct {
	Sum     string // "sha256sum", "shasum -a 256" or ""
	Reflink bool   // cp --reflink=auto
	Tar     bool
}

// CurrentDirError means current is a real folder, not a link: the server
// was deployed in place. hoist changes nothing.
type CurrentDirError struct{ Path string }

func (e *CurrentDirError) Error() string {
	return e.Path + " is a folder, not a link to a release"
}

// MissingSharedError lists shared files the server lacks; a release would
// link to nothing.
type MissingSharedError struct{ Paths []string }

func (e *MissingSharedError) Error() string {
	return fmt.Sprintf("shared %s missing on the server: %s", map[bool]string{true: "file is", false: "files are"}[len(e.Paths) == 1], strings.Join(e.Paths, ", "))
}

// Commands the strategy runs; remotetest.Shell answers the same strings.
const (
	probeCommand = "command -v sha256sum >/dev/null 2>&1 && echo sha256sum; command -v shasum >/dev/null 2>&1 && echo shasum; " +
		"command -v tar >/dev/null 2>&1 && echo tar; cp --reflink=auto --help >/dev/null 2>&1 && echo reflink; true"
	listCommand   = `find . \( -type f -o -type l \) -print0`
	removeCommand = "xargs -0 rm -rf --"
)

func rmCommand(paths ...string) string {
	q := make([]string, len(paths))
	for i, p := range paths {
		q[i] = remote.ShellQuote(p)
	}
	return "rm -rf -- " + strings.Join(q, " ")
}

func extractCommand(dir string) string {
	return "mkdir -p " + remote.ShellQuote(dir) + " && tar -xzf - -C " + remote.ShellQuote(dir)
}

func copyCommand(reflink bool, from, to string) string {
	flags := "-a"
	if reflink {
		flags += " --reflink=auto"
	}
	return "cp " + flags + " " + remote.ShellQuote(from) + " " + remote.ShellQuote(to)
}

func shell(c remote.Client) (remote.ShellClient, error) {
	sc, ok := remote.AsShell(c)
	if !ok {
		return nil, errors.New("release targets need commands on the server (protocol = \"ssh\")")
	}
	return sc, nil
}

// probe finds the tools the server offers.
func probe(ctx context.Context, sc remote.ShellClient) (Tools, error) {
	var out bytes.Buffer
	if _, err := sc.Exec(ctx, probeCommand, remote.ExecOptions{Stdout: &out}); err != nil {
		return Tools{}, fmt.Errorf("probe the server's tools: %w", err)
	}
	var t Tools
	for _, l := range strings.Fields(out.String()) {
		switch l {
		case "sha256sum":
			t.Sum = "sha256sum"
		case "shasum":
			if t.Sum == "" {
				t.Sum = "shasum -a 256"
			}
		case "tar":
			t.Tar = true
		case "reflink":
			t.Reflink = true
		}
	}
	return t, nil
}

// readCurrent returns the release current points at ("" when there is none).
func readCurrent(ctx context.Context, sc remote.ShellClient, root string) (string, error) {
	cur := meta.CurrentPath(root)
	target, err := sc.ReadLink(ctx, cur)
	if err == nil {
		id := path.Base(target)
		if !meta.IsReleaseID(id) || path.Clean(target) != meta.ReleasesDir+"/"+id {
			return "", fmt.Errorf("%s points at %s, which is not a release hoist made", cur, target)
		}
		return id, nil
	}
	if !errors.Is(err, fs.ErrNotExist) {
		e, serr := sc.Stat(ctx, cur)
		switch {
		case serr == nil && e.IsDir:
			return "", &CurrentDirError{Path: cur}
		case serr == nil:
			return "", fmt.Errorf("%s is a file, not a link to a release", cur)
		case !errors.Is(serr, fs.ErrNotExist):
			return "", fmt.Errorf("read %s: %w", cur, err)
		}
		return "", nil
	}
	if e, serr := sc.Stat(ctx, cur); serr == nil {
		if e.IsDir {
			return "", &CurrentDirError{Path: cur}
		}
		return "", fmt.Errorf("%s is a file, not a link to a release", cur)
	}
	return "", nil
}

// listReleases returns the release folders below root, oldest first.
func listReleases(ctx context.Context, c remote.Client, root string) ([]string, error) {
	dir := remote.Join(root, meta.ReleasesDir)
	es, err := c.List(ctx, dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("list %s: %w", dir, err)
	}
	var ids []string
	for _, e := range es {
		if e.IsDir && meta.IsReleaseID(e.Name) {
			ids = append(ids, e.Name)
		}
	}
	sort.Strings(ids)
	return ids, nil
}

// inspectRelease reads the layout below root: current, its record and checksums, the releases.
func inspectRelease(ctx context.Context, sc remote.ShellClient, spec Spec) (*ReleaseState, error) {
	root := spec.RemoteRoot
	rs := &ReleaseState{}
	var err error
	if rs.Tools, err = probe(ctx, sc); err != nil {
		return nil, err
	}
	if rs.Current, err = readCurrent(ctx, sc, root); err != nil {
		return nil, err
	}
	if rs.Releases, err = listReleases(ctx, sc, root); err != nil {
		return nil, err
	}
	if rs.Current == "" {
		return rs, nil
	}
	if !slices.Contains(rs.Releases, rs.Current) {
		return nil, fmt.Errorf("current points at release %s, which is not on the server", rs.Current)
	}
	store := meta.Store{C: sc, Root: root}
	if rec, _, err := store.ReadRelease(ctx, rs.Current); err == nil {
		rs.Record = rec
	} else if !errors.Is(err, fs.ErrNotExist) {
		rs.SumsNote = err.Error()
	}
	sums, err := store.ReadReleaseSums(ctx, rs.Current)
	switch {
	case err == nil:
		rs.Sums = sums
	case errors.Is(err, fs.ErrNotExist):
		rs.SumsNote = "release " + rs.Current + " has no checksum record"
	default:
		rs.SumsNote = err.Error()
	}
	return rs, nil
}

// checkHot runs the server's sha256 tool over the live release.
func checkHot(ctx context.Context, sc remote.ShellClient, root string, rs *ReleaseState) error {
	if rs.Sums == nil || len(rs.Sums) == 0 {
		return nil
	}
	if rs.Tools.Sum == "" {
		rs.SumsNote = "no sha256sum or shasum on the server, so edits made there are not detected"
		return nil
	}
	var out bytes.Buffer
	_, err := sc.Exec(ctx, rs.Tools.Sum+" -c --quiet", remote.ExecOptions{Dir: meta.ReleasePath(root, rs.Current),
		Stdin: bytes.NewReader(meta.FormatSums(rs.Sums)), Stdout: &out})
	if err != nil {
		return fmt.Errorf("check release %s: %w", rs.Current, err)
	}
	for p := range failedSums(&out) {
		if _, known := rs.Sums[p]; known {
			rs.Hot = append(rs.Hot, p)
		}
	}
	sort.Strings(rs.Hot)
	return nil
}

// failedSums parses `sha256sum -c --quiet`: each failed path, and whether it
// could not be read (missing) rather than differing.
func failedSums(out io.Reader) map[string]bool {
	failed := map[string]bool{}
	sc := bufio.NewScanner(out)
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	for sc.Scan() {
		l := sc.Text()
		escaped := strings.HasPrefix(l, `\`)
		for _, suf := range []string{": FAILED open or read", ": FAILED"} {
			if p, ok := strings.CutSuffix(l, suf); ok {
				if escaped {
					p = strings.NewReplacer(`\\`, `\`, `\n`, "\n").Replace(p[1:])
				}
				failed[strings.TrimPrefix(p, "./")] = suf != ": FAILED"
				break
			}
		}
	}
	return failed
}

// sharedRel reports whether rel lies at or below one of the shared paths,
// and which one.
func sharedRel(shared []string, rel string) (string, bool) {
	for _, s := range shared {
		p := strings.TrimSuffix(s, "/")
		if rel == p || strings.HasPrefix(rel, p+"/") {
			return s, true
		}
	}
	return "", false
}

func (Releases) Prepare(ctx context.Context, c remote.Client, spec Spec, backupDir string, progress func(done, total int)) (*Inspection, error) {
	rp := spec.Release
	if progress == nil {
		progress = func(int, int) {}
	}
	if rp == nil {
		return nil, errors.New("deploy: the releases strategy needs a release plan")
	}
	sc, err := shell(c)
	if err != nil {
		return nil, err
	}
	rs, err := inspectRelease(ctx, sc, spec)
	if err != nil {
		return nil, err
	}
	in := &Inspection{byRemote: map[string]int{}, Release: rs}
	if m, err := meta.ParseMarker(spec.PrevMarker); err == nil && m != nil && m.Release != rs.Current && (rs.Current != "" || m.Release != "") {
		what := "names no release"
		if m.Release != "" {
			what = "names release " + m.Release
		}
		cur := "no release"
		if rs.Current != "" {
			cur = "release " + rs.Current
		}
		in.ExtraDrift = append(in.ExtraDrift, State{Item: Item{Rel: meta.CurrentLink}, Drift: "current points at " + cur + ", but the deploy marker " + what})
	}
	if rp.SwitchTo != "" {
		return in, prepareSwitch(ctx, sc, spec, in)
	}
	if rp.Partial && rs.Current != "" && rs.Sums == nil {
		return nil, fmt.Errorf("a partial push copies the live release, but %s; push the whole release", rs.SumsNote)
	}
	if err := checkHot(ctx, sc, spec.RemoteRoot, rs); err != nil {
		return nil, err
	}
	if err := checkShared(ctx, sc, spec, rs); err != nil {
		return nil, err
	}
	hot := map[string]bool{}
	for _, p := range rs.Hot {
		hot[p] = true
	}
	inTree := map[string]bool{}
	total := len(spec.Uploads)
	for i, it := range spec.Uploads {
		if i%50 == 0 {
			progress(i, total)
		}
		inTree[it.Rel] = true
		st := State{Item: it}
		if _, ok := sharedRel(rp.Shared, it.Rel); ok {
			// Lives in shared/, linked in; it only seeds a missing shared folder.
			st.Exists, st.Same = true, true
		} else if sum, ok := rs.Sums[it.Rel]; ok {
			st.Exists = true
			st.Sum, _ = parseSum(sum)
			st.Base = Expect{Known: true, Exists: true, Sum: st.Sum}
			_, local, line, err := hashText(it.Local)
			if err != nil {
				return nil, err
			}
			st.Same, st.Conflict = hexSum(local) == sum && !hot[it.Rel], line
		}
		in.add(st)
	}
	progress(total, total)
	if !rp.Partial {
		var gone []string
		for rel := range rs.Sums {
			if !inTree[rel] {
				if _, ok := sharedRel(rp.Shared, rel); !ok {
					gone = append(gone, rel)
				}
			}
		}
		sort.Strings(gone)
		for _, rel := range gone {
			it := Item{Op: Delete, Rel: rel, Remote: remote.Join(meta.CurrentPath(spec.RemoteRoot), rel)}
			st := State{Item: it, Exists: true}
			st.Sum, _ = parseSum(rs.Sums[rel])
			in.Implied = append(in.Implied, it)
			in.add(st)
		}
	}
	// Hot edits block what replaces them; a partial push keeps the others.
	rs.hotSums = map[string]string{}
	for _, rel := range rs.Hot {
		idx, ok := in.byRemote[remote.Join(meta.CurrentPath(spec.RemoteRoot), rel)]
		saved := "files/" + rel
		size, sum, err := download(ctx, c, remote.Join(meta.ReleasePath(spec.RemoteRoot, rs.Current), rel), filepath.Join(backupDir, filepath.FromSlash(saved)))
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return nil, err
		}
		if err == nil {
			rs.hotSums[rel] = hexSum(sum)
		}
		if !ok {
			continue
		}
		st := &in.States[idx]
		st.Drift = "changed on the server since release " + rs.Current + " was uploaded"
		if err == nil {
			st.Size, st.Saved, st.Sum = size, saved, sum
			if p := spec.Pulled[rel]; p != "" && p == hexSum(sum) {
				st.Drift, st.Pulled = "", true
			}
			if err := knownContent(st, spec, rs.Sums[rel]); err != nil {
				return nil, err
			}
			if err := st.acceptLineEndings(filepath.Join(backupDir, filepath.FromSlash(saved))); err != nil {
				return nil, err
			}
		} else {
			st.Drift = "deleted on the server since release " + rs.Current + " was uploaded"
		}
	}
	// Server copies of changed files, for line counts and diffs.
	n := 0
	for i := range in.States {
		st := &in.States[i]
		if !st.Exists || st.Same || st.Saved != "" || st.Item.Op != Upload || n >= maxDiffDownloads {
			continue
		}
		n++
		saved := "files/" + st.Item.Rel
		size, sum, err := download(ctx, c, remote.Join(meta.ReleasePath(spec.RemoteRoot, rs.Current), st.Item.Rel), filepath.Join(backupDir, filepath.FromSlash(saved)))
		if err == nil && hexSum(sum) == hexSum(st.Sum) {
			st.Size, st.Saved = size, saved
		}
	}
	return in, nil
}

// knownContent gives st the content the live release was uploaded with, when
// git still holds exactly that (sum is its recorded checksum).
func knownContent(st *State, spec Spec, sum string) error {
	if spec.Base != nil {
		e, err := spec.Base(st.Item)
		if err != nil {
			return fmt.Errorf("%s: base: %w", st.Item.Rel, err)
		}
		if e.Content != nil && hexSum(e.Sum) == sum {
			st.Base = e
		}
	}
	st.Base.setPulled(spec, st.Item.Rel)
	return nil
}

// maxDiffDownloads bounds the server copies a release plan fetches for diffs.
const maxDiffDownloads = 200

func (in *Inspection) add(st State) {
	in.byRemote[st.Item.Remote] = len(in.States)
	in.States = append(in.States, st)
}

// checkShared finds shared folders to create and stops on missing shared files.
func checkShared(ctx context.Context, c remote.Client, spec Spec, rs *ReleaseState) error {
	shared := remote.Join(spec.RemoteRoot, meta.SharedDir)
	var missing []string
	for _, s := range spec.Release.Shared {
		p := strings.TrimSuffix(s, "/")
		e, err := c.Stat(ctx, remote.Join(shared, p))
		switch {
		case errors.Is(err, fs.ErrNotExist) && strings.HasSuffix(s, "/"):
			rs.MissingShared = append(rs.MissingShared, p)
		case errors.Is(err, fs.ErrNotExist):
			missing = append(missing, p)
		case err != nil:
			return fmt.Errorf("check %s: %w", remote.Join(shared, p), err)
		case strings.HasSuffix(s, "/") && !e.IsDir:
			return fmt.Errorf("shared folder %s is a file on the server", p)
		case !strings.HasSuffix(s, "/") && e.IsDir:
			return fmt.Errorf("shared file %s is a folder on the server", p)
		}
	}
	if len(missing) > 0 {
		return &MissingSharedError{Paths: missing}
	}
	return nil
}

// prepareSwitch checks the release a rollback switches to.
func prepareSwitch(ctx context.Context, sc remote.ShellClient, spec Spec, in *Inspection) error {
	rs, id := in.Release, spec.Release.SwitchTo
	if id == rs.Current {
		return fmt.Errorf("release %s is already live", id)
	}
	if !slices.Contains(rs.Releases, id) {
		return fmt.Errorf("release %s is not on the server", id)
	}
	store := meta.Store{C: sc, Root: spec.RemoteRoot}
	rec, _, err := store.ReadRelease(ctx, id)
	if err != nil {
		return fmt.Errorf("release %s: %w", id, err)
	}
	if rec.State == meta.ReleaseStaging {
		return fmt.Errorf("release %s never went live (state staging)", id)
	}
	rs.Target = rec
	for _, it := range append(append([]Item{}, spec.Uploads...), spec.Deletes...) {
		st := State{Item: it}
		if sum, ok := rs.Sums[it.Rel]; ok {
			st.Exists = true
			st.Sum, _ = parseSum(sum)
		}
		in.add(st)
	}
	return nil
}

// releaseRun executes one approved release job.
type releaseRun struct {
	ctx  context.Context // checked until the switch
	live context.Context
	sc   remote.ShellClient
	job  *Job
	rp   *ReleasePlan
	rs   *ReleaseState
	root string
	on   func(Event)
	out  Outcome
	// started is when the running step began; sent and kept what the upload did.
	started    time.Time
	sent, kept int
	sentBytes  int64
}

func (r *releaseRun) step(stage Stage, status Status, detail string, err error) {
	if status == Running {
		r.started = time.Now()
	}
	r.on(Event{Stage: stage, Index: -1, Status: status, Detail: detail, Err: err})
}

// done ends the running step and reports what it did.
func (r *releaseRun) done(s Step) {
	s.Took = time.Since(r.started)
	r.out.Steps = append(r.out.Steps, s)
	r.on(Event{Stage: s.Stage, Index: -1, Status: Done, Detail: s.Detail, Step: &s})
}

func (r *releaseRun) warn(f string, a ...any) {
	r.out.Warnings = append(r.out.Warnings, fmt.Sprintf(f, a...))
}

func (Releases) Execute(ctx context.Context, c remote.Client, job *Job, on func(Event)) Outcome {
	if !job.Approved() {
		return Outcome{State: Unchanged, Err: ErrNotApproved}
	}
	if on == nil {
		on = func(Event) {}
	}
	start := time.Now()
	sc, err := shell(c)
	if err == nil && job.Release == nil && job.Inspection.Release != nil && len(job.Leftovers) > 0 {
		return cleanReleases(ctx, sc, job, on)
	}
	if err != nil || job.Release == nil || job.Inspection.Release == nil {
		if err == nil {
			err = errors.New("deploy: a release job needs a release plan")
		}
		return Outcome{State: Unchanged, Err: err}
	}
	r := &releaseRun{ctx: ctx, live: context.WithoutCancel(ctx), sc: sc, job: job, rp: job.Release, rs: job.Inspection.Release, root: job.RemoteRoot, on: on}
	r.out.PreviousRelease = r.rs.Current
	if m := job.Manifest; m != nil {
		m.PreviousRelease = r.rs.Current
		m.Release = r.rp.ID
		if r.rp.SwitchTo != "" {
			m.Release = r.rp.SwitchTo
		}
		m.Entries = []ManifestEntry{}
		m.State = StatePending
		if err := SaveManifest(job.BackupDir, m); err != nil {
			return Outcome{State: Unchanged, Err: fmt.Errorf("write backup manifest: %w", err)}
		}
	}
	if r.rp.SwitchTo != "" {
		r.switchBack()
	} else {
		r.push()
	}
	r.out.Took = time.Since(start)
	if m := job.Manifest; m != nil {
		m.State = map[OutcomeState]string{Complete: StateDeployed, MarkerFailed: StateDeployed, TaskFailed: StateDeployed,
			Unchanged: StateUnchanged, Inconsistent: StateInconsistent}[r.out.State]
		m.WroteMarker = r.out.State == Complete || r.out.State == TaskFailed
		if m.WroteMarker && job.Marker != nil {
			m.WrittenMarker = job.Marker
		}
		m.Tasks = r.out.Tasks
		if r.out.State == Unchanged {
			m.Release = ""
		}
		if err := SaveManifest(job.BackupDir, m); err != nil {
			r.warn("could not update the backup manifest: %v", err)
		}
	}
	return r.out
}

// treeFile is one file of the new release.
type treeFile struct {
	item     Item
	sum      string
	conflict int // line of the first conflict block
}

func (r *releaseRun) fail(stage Stage, err error) {
	r.out.State, r.out.Err, r.out.Stage = Unchanged, err, stage
	if r.ctx.Err() != nil && errors.Is(err, r.ctx.Err()) {
		r.out.Err = r.ctx.Err()
	}
}

// push builds, uploads and switches to a new release.
func (r *releaseRun) push() {
	tree, err := r.tree()
	if err != nil {
		return
	}
	if r.ctx.Err() != nil {
		r.fail(StageRelease, r.ctx.Err())
		return
	}
	id := r.rp.ID
	staging, release := meta.StagingPath(r.root, id), meta.ReleasePath(r.root, id)
	// Ids have one-second resolution; never stage over an existing release or its record.
	if slices.Contains(r.rs.Releases, id) || r.exists(release) || r.exists(staging) {
		r.fail(StageRelease, fmt.Errorf("release %s already exists on the server; push again", id))
		return
	}
	sums := map[string]string{}
	for rel, f := range tree {
		sums[rel] = f.sum
	}
	if err := r.stage(tree, staging); err != nil {
		r.removeRelease(staging, id)
		r.fail(StageRelease, err)
		return
	}
	r.done(Step{Stage: StageRelease, Detail: id, Files: r.sent, Bytes: r.sentBytes, Kept: r.kept})
	if err := r.linkShared(staging); err != nil {
		r.removeRelease(staging, id)
		r.fail(StageShared, err)
		return
	}
	rec := r.rp.Record
	rec.Schema, rec.ID, rec.State, rec.Previous = meta.ReleaseSchema, id, meta.ReleaseStaging, r.rs.Current
	if rec.CreatedAt.IsZero() {
		rec.CreatedAt = time.Now().UTC().Truncate(time.Second)
	}
	if r.rp.Partial {
		rec.Base = r.rs.Current
	}
	if r.job.Manifest != nil {
		rec.Backup = r.job.Manifest.ID
	}
	store := r.store()
	runID := meta.NewRunID()
	if err := store.WriteReleaseSums(r.live, id, meta.FormatSums(sums), runID); err != nil {
		r.removeRelease(staging, id)
		r.fail(StageRelease, err)
		return
	}
	if err := store.WriteRelease(r.live, &rec, runID); err != nil {
		r.removeRelease(staging, id)
		r.fail(StageRelease, err)
		return
	}
	if err := r.sc.PosixRename(r.live, staging, release); err != nil {
		r.removeRelease(staging, id)
		r.fail(StageRelease, fmt.Errorf("rename %s: %w", staging, err))
		return
	}
	// Before the tasks, so a stop never follows a task that changed the database.
	if err := r.recheck(); err != nil {
		r.removeRelease(release, id)
		r.fail(StageRecheck, err)
		return
	}

	if failed, destructive := r.tasks(hookBeforeSwitch, release); failed {
		r.removeRelease(release, id)
		err := fmt.Errorf("before_switch task %s failed", failedTask(r.out.Tasks))
		if r.ctx.Err() != nil {
			err = r.ctx.Err()
		}
		r.fail(StageBeforeSwitch, err)
		if destructive {
			r.warn("a task that changes the database ran before the failure (%s); the database may already expect release %s", destructiveTasks(r.out.Tasks), id)
		}
		return
	}
	if r.ctx.Err() != nil {
		r.removeRelease(release, id)
		r.fail(StageBeforeSwitch, r.ctx.Err())
		return
	}
	if err := r.switchTo(id); err != nil {
		r.removeRelease(release, id)
		r.fail(StageSwitch, err)
		return
	}
	r.activate(&rec)
	if !r.writeMarker() {
		return
	}
	if failed, _ := r.tasks(hookAfterSwitch, release); failed {
		r.out.State, r.out.Stage = TaskFailed, StageAfterSwitch
		r.out.Err = fmt.Errorf("after_switch task %s failed; release %s is live", failedTask(r.out.Tasks), id)
		return
	}
	r.prune()
	r.out.State = Complete
}

const (
	hookBeforeSwitch  = "before_switch"
	hookAfterSwitch   = "after_switch"
	hookAfterRollback = "after_rollback"
)

// failedTask names the first failed task, or "".
func failedTask(rs []task.Result) string {
	for _, r := range rs {
		if r.Status == task.Failed {
			return r.Name
		}
	}
	return ""
}

func destructiveTasks(rs []task.Result) string {
	var names []string
	for _, r := range rs {
		if r.Destructive && r.Status != task.Skipped {
			names = append(names, r.Name)
		}
	}
	return strings.Join(names, ", ")
}

// tree is the content of the new release: the build's output, or the
// prepared files; a partial push adds its uploads to the live release.
func (r *releaseRun) tree() (map[string]treeFile, error) {
	tree := map[string]treeFile{}
	add := func(it Item) error {
		if _, ok := sharedRel(r.rp.Shared, it.Rel); ok {
			return nil
		}
		_, sum, line, err := hashText(it.Local)
		if err != nil {
			return err
		}
		tree[it.Rel] = treeFile{item: it, sum: hexSum(sum), conflict: line}
		return nil
	}
	leftOut := map[string]bool{}
	for _, it := range r.job.LeftOut {
		leftOut[it.Rel] = true
	}
	var items []Item
	switch {
	case r.rp.Partial:
		for rel, sum := range r.rs.Sums {
			tree[rel] = treeFile{sum: sum}
		}
		for rel, sum := range r.rs.hotSums {
			tree[rel] = treeFile{sum: sum}
		}
		items = r.job.Uploads
	case r.rp.Build != nil:
		r.step(StageBuild, Running, "", nil)
		built, res, err := r.rp.Build(r.ctx)
		r.out.Tasks = append(r.out.Tasks, res...)
		if err != nil {
			r.step(StageBuild, Failed, "", err)
			if r.ctx.Err() != nil {
				err = r.ctx.Err()
			}
			r.fail(StageBuild, err)
			return nil, err
		}
		r.step(StageBuild, Done, "", nil)
		items = built
	default:
		items = append(append([]Item{}, r.job.Uploads...), r.job.Identical...)
	}
	for _, it := range items {
		if leftOut[it.Rel] {
			continue
		}
		if err := add(it); err != nil {
			r.fail(StageRelease, err)
			return nil, err
		}
	}
	if r.rp.Build != nil && !r.rp.Partial {
		if err := r.buildConflicts(tree); err != nil {
			r.fail(StageBuild, err)
			return nil, err
		}
	}
	return tree, nil
}

// seeds are build files below shared folders the server does not have yet.
func (r *releaseRun) seeds() []Item {
	var out []Item
	for _, it := range append(append([]Item{}, r.job.Uploads...), r.job.Identical...) {
		if s, ok := sharedRel(r.rp.Shared, it.Rel); ok && strings.HasSuffix(s, "/") && slices.Contains(r.rs.MissingShared, strings.TrimSuffix(s, "/")) {
			out = append(out, it)
		}
	}
	return out
}

// stage fills the staging folder: a copy of the live release with the
// changed files replaced, or every file when there is nothing to copy.
func (r *releaseRun) stage(tree map[string]treeFile, staging string) error {
	r.step(StageRelease, Running, r.rp.ID, nil)
	if err := r.sc.MkdirAll(r.live, remote.Join(r.root, meta.ReleasesDir)); err != nil {
		return err
	}
	var send []treeFile
	copied := false
	if r.rs.Current != "" && r.rs.Sums != nil {
		var err error
		if copied, err = r.copyLive(staging, tree); err != nil {
			return err
		}
	}
	forced := map[string]bool{}
	if !r.rp.Partial {
		for _, p := range r.rs.Hot {
			forced[p] = true
		}
	}
	for rel, f := range tree {
		if !copied || r.rs.Sums[rel] != f.sum || forced[rel] {
			if f.item.Local == "" {
				return fmt.Errorf("deploy: no content for %s", rel)
			}
			send = append(send, f)
		}
	}
	for _, it := range r.seeds() {
		send = append(send, treeFile{item: it})
	}
	sort.Slice(send, func(i, j int) bool { return send[i].item.Rel < send[j].item.Rel })
	if copied {
		r.kept = max(0, len(tree)-len(send))
	}
	if len(send) == 0 && copied {
		return nil
	}
	r.sent = len(send)
	return r.upload(staging, send)
}

// copyLive copies the live release into staging and removes what the new
// release changes or no longer has. It reports false when the copy failed
// and the release has to be uploaded whole.
func (r *releaseRun) copyLive(staging string, tree map[string]treeFile) (bool, error) {
	live := meta.ReleasePath(r.root, r.rs.Current)
	var errb bytes.Buffer
	code, err := r.sc.Exec(r.ctx, copyCommand(r.rs.Tools.Reflink, live, staging), remote.ExecOptions{Stderr: &errb})
	if err != nil {
		return false, err
	}
	if code != 0 {
		r.warn("copying release %s failed (%s); uploading every file", r.rs.Current, strings.TrimSpace(errb.String()))
		if _, err := r.sc.Exec(r.live, rmCommand(staging), remote.ExecOptions{}); err != nil {
			return false, err
		}
		return false, nil
	}
	var list bytes.Buffer
	code, err = r.sc.Exec(r.ctx, listCommand, remote.ExecOptions{Dir: staging, Stdout: &list})
	if err != nil {
		return true, err
	}
	if code != 0 {
		return true, fmt.Errorf("list %s: exit status %d", staging, code)
	}
	forced := map[string]bool{}
	if !r.rp.Partial {
		for _, p := range r.rs.Hot {
			forced[p] = true
		}
	}
	var drop bytes.Buffer
	for _, p := range strings.Split(list.String(), "\x00") {
		rel := strings.TrimPrefix(p, "./")
		if rel == "" || rel == "." {
			continue
		}
		f, keep := tree[rel]
		_, recorded := r.rs.Sums[rel]
		// Files the live release does not record (caches written at run time) do not carry over.
		if keep && recorded && r.rs.Sums[rel] == f.sum && !forced[rel] {
			continue
		}
		drop.WriteString(p + "\x00")
	}
	if drop.Len() > 0 {
		code, err := r.sc.Exec(r.ctx, removeCommand, remote.ExecOptions{Dir: staging, Stdin: &drop})
		if err != nil {
			return true, err
		}
		if code != 0 {
			return true, fmt.Errorf("remove changed files in %s: exit status %d", staging, code)
		}
	}
	return true, nil
}

// upload streams files as a gzipped tar into dir.
func (r *releaseRun) upload(dir string, files []treeFile) error {
	pr, pw := io.Pipe()
	var sent atomic.Int64
	go func() {
		pw.CloseWithError(writeTar(pw, files, r.rp.Executable, func(n int64) {
			r.on(Event{Stage: StageRelease, Index: -1, Status: Running, Bytes: sent.Add(n), Detail: r.rp.ID})
		}))
	}()
	var errb bytes.Buffer
	code, err := r.sc.Exec(r.ctx, extractCommand(dir), remote.ExecOptions{Stdin: pr, Stderr: &errb})
	pr.CloseWithError(errors.New("upload stopped"))
	if err != nil {
		return err
	}
	if code != 0 {
		return fmt.Errorf("unpack the release: tar exited with %d: %s", code, strings.TrimSpace(errb.String()))
	}
	r.sentBytes = sent.Load()
	return nil
}

func writeTar(w io.Writer, files []treeFile, executable func(rel, local string) bool, progress func(int64)) error {
	gz := gzip.NewWriter(w)
	tw := tar.NewWriter(gz)
	for _, f := range files {
		fi, err := os.Stat(f.item.Local)
		if err != nil {
			return err
		}
		exec := fi.Mode().Perm()&0o111 != 0
		if executable != nil {
			exec = executable(f.item.Rel, f.item.Local)
		}
		mode := int64(0o644)
		if exec {
			mode = 0o755
		}
		if err := tw.WriteHeader(&tar.Header{Name: f.item.Rel, Mode: mode, Size: fi.Size(), ModTime: fi.ModTime(), Typeflag: tar.TypeReg}); err != nil {
			return err
		}
		src, err := os.Open(f.item.Local)
		if err != nil {
			return err
		}
		_, err = io.Copy(tw, remote.WithProgress(src, progress))
		src.Close()
		if err != nil {
			return err
		}
	}
	if err := tw.Close(); err != nil {
		return err
	}
	return gz.Close()
}

// linkShared links the shared paths into the release; shared folders the
// server lacks are created, seeded with what the release brought along.
func (r *releaseRun) linkShared(dir string) error {
	if len(r.rp.Shared) == 0 {
		return nil
	}
	r.step(StageShared, Running, "", nil)
	shared := remote.Join(r.root, meta.SharedDir)
	var rm []string
	for _, s := range r.rp.Shared {
		p := strings.TrimSuffix(s, "/")
		if slices.Contains(r.rs.MissingShared, p) {
			dest := remote.Join(shared, p)
			if err := r.sc.MkdirAll(r.live, path.Dir(dest)); err != nil {
				return err
			}
			if e, err := r.sc.Stat(r.live, remote.Join(dir, p)); err == nil && e.IsDir {
				if err := r.sc.PosixRename(r.live, remote.Join(dir, p), dest); err != nil {
					return fmt.Errorf("move %s into %s: %w", p, shared, err)
				}
			} else if err := r.sc.MkdirAll(r.live, dest); err != nil {
				return err
			}
		}
		rm = append(rm, remote.Join(dir, p))
	}
	if code, err := r.sc.Exec(r.live, rmCommand(rm...), remote.ExecOptions{}); err != nil || code != 0 {
		if err == nil {
			err = fmt.Errorf("exit status %d", code)
		}
		return fmt.Errorf("clear shared paths in the release: %w", err)
	}
	for _, s := range r.rp.Shared {
		p := strings.TrimSuffix(s, "/")
		link := remote.Join(dir, p)
		if err := r.sc.MkdirAll(r.live, path.Dir(link)); err != nil {
			return err
		}
		up := strings.Repeat("../", strings.Count(p, "/")+2)
		if err := r.sc.Symlink(r.live, up+meta.SharedDir+"/"+p, link); err != nil {
			return fmt.Errorf("link %s: %w", p, err)
		}
	}
	r.done(Step{Stage: StageShared, Items: r.rp.Shared})
	return nil
}

// tasks runs a hook's tasks; it reports a failure and whether a
// destructive task ran.
func (r *releaseRun) tasks(hook, dir string) (failed, destructive bool) {
	if r.rp.Tasks == nil {
		return false, false
	}
	// The tasks report themselves through the app's task events.
	res := r.rp.Tasks(r.ctx, hook, dir)
	if len(res) == 0 {
		return false, false
	}
	r.out.Tasks = append(r.out.Tasks, res...)
	for _, t := range res {
		if t.Status == task.Failed {
			failed = true
		}
		if t.Destructive && t.Status != task.Skipped {
			destructive = true
		}
	}
	return failed, destructive
}

// switchTo points current at release id atomically.
func (r *releaseRun) switchTo(id string) error {
	r.step(StageSwitch, Running, id, nil)
	tmp := meta.CurrentTempPath(r.root, meta.NewRunID())
	if err := r.sc.Symlink(r.live, meta.ReleasesDir+"/"+id, tmp); err != nil {
		return fmt.Errorf("create %s: %w", tmp, err)
	}
	if err := r.sc.PosixRename(r.live, tmp, meta.CurrentPath(r.root)); err != nil {
		_ = r.sc.Remove(r.live, tmp)
		return fmt.Errorf("switch current to %s: %w", id, err)
	}
	r.out.Release = id
	r.done(Step{Stage: StageSwitch, Detail: id})
	return nil
}

// activate records rec as active and the release before it as retired.
func (r *releaseRun) activate(rec *meta.ReleaseRecord) {
	store := r.store()
	rec.State, rec.ActivatedAt = meta.ReleaseActive, time.Now().UTC().Truncate(time.Second)
	if err := store.WriteRelease(r.live, rec, meta.NewRunID()); err != nil {
		r.warn("could not record release %s as active: %v", rec.ID, err)
	}
	if prev := r.rs.Record; prev != nil && prev.ID != rec.ID {
		p := *prev
		p.State = meta.ReleaseRetired
		if err := store.WriteRelease(r.live, &p, meta.NewRunID()); err != nil {
			r.warn("could not record release %s as retired: %v", p.ID, err)
		}
	}
}

// writeMarker writes the deploy marker after the switch.
func (r *releaseRun) writeMarker() bool {
	if r.job.Marker == nil {
		return true
	}
	r.step(StageMarker, Running, "", nil)
	if err := r.store().WriteMarker(r.live, r.job.Marker, meta.NewRunID()); err != nil {
		r.step(StageMarker, Failed, "", err)
		r.out.State, r.out.Err, r.out.Stage = MarkerFailed, err, StageMarker
		return false
	}
	r.out.Marker = r.job.Marker
	r.step(StageMarker, Done, "", nil)
	return true
}

// removeRelease deletes a release that did not go live and its records.
func (r *releaseRun) exists(p string) bool {
	_, err := r.sc.Stat(r.live, p)
	return err == nil
}

func (r *releaseRun) removeRelease(dir, id string) {
	r.step(StageRemove, Running, id, nil)
	if code, err := r.sc.Exec(r.live, rmCommand(dir), remote.ExecOptions{}); err != nil || code != 0 {
		r.warn("could not remove %s; hoist clean removes it", dir)
	}
	if err := r.store().RemoveRelease(r.live, id); err != nil {
		r.warn("%v", err)
	}
}

// prune removes the oldest releases beyond keep_releases, never the live one.
func (r *releaseRun) prune() {
	keep := r.rp.Keep
	if keep < 1 {
		keep = 1
	}
	ids, err := listReleases(r.live, r.sc, r.root)
	if err != nil {
		r.warn("could not list old releases: %v", err)
		return
	}
	if len(ids) <= keep {
		return
	}
	r.step(StagePrune, Running, "", nil)
	for _, id := range ids[:len(ids)-keep] {
		if id == r.out.Release {
			continue
		}
		if code, err := r.sc.Exec(r.live, rmCommand(meta.ReleasePath(r.root, id)), remote.ExecOptions{}); err != nil || code != 0 {
			r.warn("could not remove old release %s", id)
			continue
		}
		if err := r.store().RemoveRelease(r.live, id); err != nil {
			r.warn("%v", err)
		}
		r.out.Pruned = append(r.out.Pruned, id)
	}
	if len(r.out.Pruned) > 0 {
		r.done(Step{Stage: StagePrune, Items: r.out.Pruned})
	}
}

// switchBack points current at an earlier release (rollback).
func (r *releaseRun) switchBack() {
	id := r.rp.SwitchTo
	if r.ctx.Err() != nil {
		r.fail(StageSwitch, r.ctx.Err())
		return
	}
	if cur, err := readCurrent(r.ctx, r.sc, r.root); err != nil || cur != r.rs.Current {
		if err == nil {
			err = &ChangedError{Changes: []ServerChange{{meta.CurrentLink, "now points at release " + cur}}}
		}
		r.fail(StageRecheck, err)
		return
	}
	if err := r.switchTo(id); err != nil {
		r.fail(StageSwitch, err)
		return
	}
	rec := *r.rs.Target
	r.activate(&rec)
	if !r.writeMarker() {
		return
	}
	if failed, _ := r.tasks(hookAfterRollback, meta.ReleasePath(r.root, id)); failed {
		r.out.State, r.out.Stage = TaskFailed, StageAfterSwitch
		r.out.Err = fmt.Errorf("after_rollback task %s failed; release %s is live", failedTask(r.out.Tasks), id)
		return
	}
	r.out.State = Complete
}

func (r *releaseRun) store() meta.Store { return meta.Store{C: r.sc, Root: r.root} }

// PlanRollback undoes a release push by switching back to the release that
// was live before it.
func (Releases) PlanRollback(m *Manifest, _ string) (RollbackPlan, error) {
	if m.PreviousRelease == "" {
		return RollbackPlan{}, fmt.Errorf("backup %s was the first release on %s; there is nothing before it to switch to", m.ID, m.Target)
	}
	return RollbackPlan{Release: m.PreviousRelease}, nil
}

// SumFile hashes a local file the way release checksums record it.
func SumFile(p string) (string, error) {
	_, sum, err := hashFile(p)
	return hexSum(sum), err
}

// SumBytes is the checksum of b as release records store it.
func SumBytes(b []byte) string { return hexSum(sha256.Sum256(b)) }

// ReadLive returns the release current points at ("" before the first) and
// the release folders on the server, oldest first.
func ReadLive(ctx context.Context, c remote.Client, root string) (string, []string, error) {
	sc, err := shell(c)
	if err != nil {
		return "", nil, err
	}
	cur, err := readCurrent(ctx, sc, root)
	if err != nil {
		return "", nil, err
	}
	ids, err := listReleases(ctx, sc, root)
	return cur, ids, err
}
