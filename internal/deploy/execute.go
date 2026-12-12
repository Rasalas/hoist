package deploy

import (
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
	"strings"
	"time"

	"github.com/rasalas/hoist/internal/meta"
	"github.com/rasalas/hoist/internal/remote"
	"github.com/rasalas/hoist/internal/task"
)

// Stage is the step of a run an event belongs to.
type Stage int

const (
	StageClean   Stage = iota // removing temp files of interrupted runs
	StageUpload               // phase 1: upload to temp names (or directly without temp files)
	StageSwap                 // phase 2: rename into place
	StageDelete               // phase 2: remote deletes
	StageMarker               // writing .hoist/deployed.json
	StageRestore              // putting originals back after a late failure
	// Release targets (ADR 039).
	StageBuild        // build tasks in a clean checkout
	StageRelease      // copying the live release and uploading the changes
	StageShared       // linking shared paths into the release
	StageBeforeSwitch // before_switch tasks
	StageSwitch       // pointing current at the release
	StageAfterSwitch  // after_switch (or after_rollback) tasks
	StagePrune        // removing old releases
	StageRemove       // removing a release that did not go live
	// StageRecheck compares the server with the inspection right before the swap (ADR 046).
	StageRecheck
)

func (s Stage) String() string {
	return [...]string{"clean", "upload", "swap", "delete", "marker", "restore",
		"build", "release", "shared", "before_switch", "switch", "after_switch", "prune", "remove", "recheck"}[s]
}

// Job is an approved run: the items, the remote state they were checked
// against, and the backup folder that holds the originals. Only Execute
// builds one, from an Approval.
type Job struct {
	RemoteRoot string
	Uploads    []Item // Local is the content source
	Deletes    []Item
	Temp       bool        // two-phase: temp names first, renames after all uploads succeeded
	Inspection *Inspection // never nil
	BackupDir  string
	Manifest   *Manifest // the caller fills kind, target, commits and the previous marker
	// Marker is written after everything else succeeded. With RemoveMarker
	// the marker is deleted instead; with neither it is left alone.
	Marker       []byte
	RemoveMarker bool
	Leftovers    []string // removed before phase 1
	RemoveDirs   []string // removed (if empty) after the deletes
	// Mkdirs are folders to create in phase 2; Inspection.NewDirs lists
	// every missing level so a rollback removes them again.
	Mkdirs []string
	// PruneDirs are folders the deletes leave empty (Inspection.EmptiedDirs), deepest first;
	// they are removed after the deletes and recorded in the manifest.
	PruneDirs []string
	// LeftOut are risky uploads the gate left out on LIVE.
	LeftOut []Item
	// Release is the release a release strategy builds or switches to.
	Release *ReleasePlan
	Hooks   *Hooks
	// Conflicts says which files of a build must not carry unresolved
	// conflict markers; nil checks none.
	Conflicts func(Item) bool
	// Includes is the include manifest before the run (nil without one) and
	// IncludesRaw its bytes; Identical are uploads the server already had.
	// The run updates the manifest for the files it touches (ADR 029).
	Includes    *meta.Includes
	IncludesRaw []byte
	Identical   []Item
	// Between runs between two remote steps, when the client is idle.
	Between func(ctx context.Context)
	// RetryDelays are the waits between attempts after a lost connection;
	// nil means DefaultRetryDelays.
	RetryDelays []time.Duration

	approved bool // set only by Execute
}

// Approved reports whether the gate built this job from an Approval.
// Strategies refuse jobs that are not.
func (j *Job) Approved() bool { return j != nil && j.approved }

// Items returns uploads followed by deletes, the order of Outcome.Results.
func (j *Job) Items() []Item { return append(append([]Item{}, j.Uploads...), j.Deletes...) }

// OutcomeState says what a run left on the server.
type OutcomeState string

const (
	Complete     OutcomeState = "complete"
	Unchanged    OutcomeState = "unchanged"     // failed or aborted before anything went live
	Restored     OutcomeState = "restored"      // a late failure; originals were put back
	Inconsistent OutcomeState = "inconsistent"  // a late failure and restoring failed too
	MarkerFailed OutcomeState = "marker-failed" // all files are live, the marker was not written
	// TaskFailed: the release is live, but an after_switch task failed and the
	// rest did not run (exit 4).
	TaskFailed OutcomeState = "task-failed"
)

// Outcome is the result of Execute.
type Outcome struct {
	State       OutcomeState
	Results     []Result // per item, uploads then deletes
	Err         error    // what stopped the run
	Stage       Stage    // where it stopped
	RestoreErrs []error
	Cleaned     []string
	// Left are temp files of this run that could not be removed after a
	// failure before the swap; hoist clean removes them.
	Left     []string
	Warnings []string
	Took     time.Duration
	// Marker is what the run wrote as deployed.json (nil: none written);
	// MarkerChanged is set when it wrote or removed the marker.
	Marker        []byte
	MarkerChanged bool
	// Includes is the include manifest the run wrote, nil when it left it alone.
	Includes *meta.Includes
	// RemovedDirs are the empty folders the run removed after the deletes.
	RemovedDirs []string
	// Release and PreviousRelease are what current pointed at after and
	// before a release run; Tasks are the hooks' task results.
	Release, PreviousRelease string
	Tasks                    []task.Result
	// Pruned are old releases removed after the switch.
	Pruned []string
	// Steps are the finished steps of a release run, in order.
	Steps []Step
	// Recheck is what the check before the swap cost; nil when it did not run.
	Recheck *Recheck
}

// Live reports whether the run changed live files.
func (o Outcome) Live() bool {
	return o.State == Complete || o.State == MarkerFailed || o.State == Inconsistent || o.State == TaskFailed
}

type runner struct {
	ctx     context.Context // checked between phase-1 uploads only
	live    context.Context // for remote calls: a started step always finishes
	c       remote.Client
	job     *Job
	on      func(Event)
	results []Result
	nUp     int
	runID   string
	temps   []string
	// stagedAt is when each temp upload finished (local clock).
	stagedAt []time.Time
	sums     map[string][32]byte // remote path -> sha256 of what was written
	sizes    map[string]int64

	includesRemoved bool // the old include manifest was removed in phase 2
	warnings        []string
	left            []string // temp files abortPhase1 could not remove
	pruned          []string // Job.PruneDirs that were removed
	rechecked       *Recheck
	setup           bool // Hooks.Setup started; stop it at the end
}

func (r *runner) emit(stage Stage, i int, status Status, bytes int64, err error, took time.Duration) {
	var it Item
	if i >= 0 && i < len(r.results) {
		it = r.results[i].Item
		r.results[i].Status, r.results[i].Err = status, err
		if took > 0 {
			r.results[i].Took += took
		}
	}
	r.on(Event{Stage: stage, Index: i, Item: it, Status: status, Bytes: bytes, Err: err, Took: took})
}

// Hooks are the tasks of a file-phase run: Before runs between the two
// phases, a failure there removes the temp files; After runs once the marker
// is written, a failure there leaves the files live (TaskFailed).
type Hooks struct {
	Before, After string
	Run           func(ctx context.Context, hook string) []task.Result
	// Setup runs before the swap and after everything else (ADR 052).
	Setup *Setup
}

// execute runs a job in two phases. Phase 1 uploads every file to a temp name
// next to its target; a failure or cancel there removes the temp files and
// leaves the server as it was. Phase 2 renames all temp files into place,
// applies the deletes and writes the marker; it ignores cancellation, and a
// failure puts the originals back from the backup.
func execute(ctx context.Context, c remote.Client, job *Job, on func(Event)) Outcome {
	start := time.Now()
	if on == nil {
		on = func(Event) {}
	}
	r := &runner{ctx: ctx, live: context.WithoutCancel(ctx), c: c, job: job, on: on, nUp: len(job.Uploads), runID: meta.NewRunID(),
		sums: map[string][32]byte{}, sizes: map[string]int64{}}
	for _, it := range job.Items() {
		r.results = append(r.results, Result{Item: it, Status: Queued})
	}
	out := r.run()
	if r.setup {
		if err := job.Hooks.Setup.Stop(r.live); err != nil {
			out.Warnings = append(out.Warnings, err.Error())
		}
	}
	out.Results, out.Took, out.RemovedDirs, out.Recheck, out.Left = r.results, time.Since(start), r.pruned, r.rechecked, r.left
	out.Warnings = append(out.Warnings, r.warnings...)
	if job.Manifest != nil {
		job.Manifest.State = map[OutcomeState]string{Complete: StateDeployed, MarkerFailed: StateDeployed, Unchanged: StateUnchanged,
			Restored: StateRestored, Inconsistent: StateInconsistent, TaskFailed: StateDeployed}[out.State]
		job.Manifest.WroteMarker = (out.State == Complete || out.State == TaskFailed) && (job.Marker != nil || job.RemoveMarker)
		job.Manifest.Tasks = out.Tasks
		if job.Manifest.WroteMarker && job.Marker != nil {
			job.Manifest.WrittenMarker = job.Marker
		}
		r.fillNewSums()
		job.Manifest.RemovedDirs = r.pruned
		if err := SaveManifest(job.BackupDir, job.Manifest); err != nil {
			out.Warnings = append(out.Warnings, "could not update the backup manifest: "+err.Error())
		}
	}
	return out
}

func (r *runner) run() Outcome {
	job := r.job
	if job.Manifest != nil {
		r.buildEntries()
		if err := SaveManifest(job.BackupDir, job.Manifest); err != nil {
			r.skipFrom(0)
			return Outcome{State: Unchanged, Err: fmt.Errorf("write backup manifest: %w", err)}
		}
	}
	var out Outcome
	if len(job.Leftovers) > 0 {
		r.emit(StageClean, -1, Running, 0, nil, 0)
		cleaned, problems := r.store().CleanLeftovers(r.live, job.Leftovers)
		out.Cleaned = cleaned
		for _, err := range problems {
			out.Warnings = append(out.Warnings, err.Error())
		}
	}

	// Phase 1.
	if job.Temp {
		r.temps, r.stagedAt = make([]string, r.nUp), make([]time.Time, r.nUp)
		for i, it := range job.Uploads {
			if r.ctx.Err() != nil {
				r.abortPhase1(i)
				out.State, out.Err, out.Stage = Unchanged, r.ctx.Err(), StageUpload
				return out
			}
			r.between()
			tmp := meta.TempName(it.Remote, r.runID)
			t0 := time.Now()
			r.emit(StageUpload, i, Running, 0, nil, 0)
			err := r.putRetry(i, it, tmp)
			if err != nil {
				r.temps[i] = tmp // may exist partially
				r.emit(StageUpload, i, Failed, 0, err, time.Since(t0))
				r.abortPhase1(i + 1)
				out.State, out.Err, out.Stage = Unchanged, fmt.Errorf("%s: %w", it.Rel, err), StageUpload
				return out
			}
			r.temps[i], r.stagedAt[i] = tmp, time.Now()
			r.emit(StageUpload, i, Staged, it.Size, nil, time.Since(t0))
		}
	} else if r.ctx.Err() != nil {
		r.skipFrom(0)
		out.State, out.Err, out.Stage = Unchanged, r.ctx.Err(), StageUpload
		return out
	}
	// Before the tasks too, so a stop never follows a task that changed the database.
	if changed, err := r.recheck(); changed != nil || err != nil {
		r.abortPhase1(len(r.temps))
		out.State, out.Stage = Unchanged, StageRecheck
		out.Err = err
		if changed != nil {
			out.Err = changed
		}
		if r.ctx.Err() != nil {
			out.Err = r.ctx.Err()
		}
		return out
	}
	if h := job.Hooks; h != nil && h.Setup != nil {
		r.setup = true
		if err := h.Setup.Start(r.ctx); err != nil {
			if job.Temp {
				r.abortPhase1(r.nUp)
			} else {
				r.skipFrom(0)
			}
			out.State, out.Stage, out.Err = Unchanged, StageBeforeSwitch, err
			if r.ctx.Err() != nil {
				out.Err = r.ctx.Err()
			}
			return out
		}
	}
	if h := job.Hooks; h != nil && h.Before != "" {
		res := h.Run(r.ctx, h.Before)
		out.Tasks = append(out.Tasks, res...)
		if name := failedTask(res); name != "" || r.ctx.Err() != nil {
			if job.Temp {
				r.abortPhase1(r.nUp)
			} else {
				r.skipFrom(0)
			}
			out.State, out.Stage = Unchanged, StageBeforeSwitch
			out.Err = fmt.Errorf("%s task %s failed", h.Before, name)
			if r.ctx.Err() != nil {
				out.Err = r.ctx.Err()
			}
			if d := destructiveTasks(res); d != "" {
				out.Warnings = append(out.Warnings, "a task that changes the database ran before the failure ("+d+"); the database may already expect these files")
			}
			return out
		}
	}

	// Phase 2: no cancellation from here on, the swap should be short.
	// A manifest the run will rewrite goes first, so a crash leaves none
	// rather than a wrong one.
	if r.touchesIncludes() && r.job.Includes != nil && len(job.Items()) > 0 {
		if err := r.store().RemoveIncludes(r.live); err != nil {
			out.Warnings = append(out.Warnings, err.Error())
		}
		r.includesRemoved = true
	}
	var applied []int
	for i, it := range job.Uploads {
		r.between()
		t0 := time.Now()
		r.emit(StageSwap, i, Running, 0, nil, 0)
		var err error
		if job.Temp {
			err = meta.Replace(r.live, r.c, r.temps[i], it.Remote, r.runID)
			if err != nil && remote.Transient(err) {
				err = r.recoverSwap(it, r.temps[i], err)
			}
		} else {
			err = r.put(i, it, it.Remote)
			if err != nil && remote.Transient(err) {
				r.reconnect() // a partial file is put back by the restore below
			}
		}
		if err != nil {
			r.emit(StageSwap, i, Failed, 0, err, time.Since(t0))
			if job.Temp {
				for k := i; k < r.nUp; k++ {
					_ = r.c.Remove(r.live, r.temps[k])
				}
			} else {
				applied = append(applied, i) // a direct upload may have left a partial file
			}
			return r.restore(applied, i, fmt.Errorf("%s: %w", it.Rel, err), StageSwap, out)
		}
		applied = append(applied, i)
		r.emit(StageSwap, i, Done, it.Size, nil, time.Since(t0))
	}
	for _, d := range job.Mkdirs {
		r.emit(StageSwap, -1, Running, 0, nil, 0)
		err := r.c.MkdirAll(r.live, d)
		if err == nil {
			var e remote.Entry
			if e, err = r.c.Stat(r.live, d); err == nil && !e.IsDir {
				err = fmt.Errorf("%s exists and is not a folder", d)
			}
		}
		if err != nil {
			return r.restore(applied, -1, fmt.Errorf("create %s: %w", d, err), StageSwap, out)
		}
	}
	for j, it := range job.Deletes {
		i := r.nUp + j
		r.between()
		t0 := time.Now()
		r.emit(StageDelete, i, Running, 0, nil, 0)
		if it.CaseOf != "" {
			apart, err := r.caseApart(it, job.Uploads)
			if err != nil {
				r.emit(StageDelete, i, Failed, 0, err, time.Since(t0))
				return r.restore(applied, i, fmt.Errorf("%s: %w", it.Rel, err), StageDelete, out)
			}
			if !apart {
				r.warn("%s was not deleted: the server treats it and %s as the same file", it.Rel, it.CaseOf)
				r.emit(StageDelete, i, Skipped, 0, nil, 0)
				continue
			}
		}
		err := r.c.Remove(r.live, it.Remote)
		if err != nil && remote.Transient(err) {
			err = r.recoverDelete(it, err)
		}
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			r.emit(StageDelete, i, Failed, 0, err, time.Since(t0))
			return r.restore(applied, i, fmt.Errorf("%s: %w", it.Rel, err), StageDelete, out)
		}
		applied = append(applied, i)
		r.emit(StageDelete, i, Done, 0, nil, time.Since(t0))
	}
	r.pruneDirs()

	if r.touchesIncludes() {
		if next, changed := r.newIncludes(); changed {
			if err := r.store().WriteIncludes(r.live, next.Encode(), r.tempID()); err != nil {
				out.Warnings = append(out.Warnings, "the include manifest was not written ("+err.Error()+"); the next push compares include files with the server again")
			} else {
				out.Includes = next
			}
		}
	}
	err := r.writeMarker()
	if err != nil && remote.Transient(err) && r.reconnect() == nil {
		err = r.writeMarker() // written through a temp name, so repeating it is safe
	}
	if err != nil {
		r.emit(StageMarker, -1, Failed, 0, err, 0)
		out.State, out.Err, out.Stage = MarkerFailed, err, StageMarker
		return out
	}
	for _, d := range job.RemoveDirs {
		_ = r.c.RemoveDir(r.live, d) // only succeeds when empty, which is the point
	}
	if h := job.Hooks; h != nil && h.After != "" {
		res := h.Run(r.ctx, h.After)
		out.Tasks = append(out.Tasks, res...)
		if name := failedTask(res); name != "" {
			out.State, out.Stage = TaskFailed, StageAfterSwitch
			out.Err = fmt.Errorf("%s task %s failed; the files are live", h.After, name)
			return out
		}
	}
	out.State = Complete
	return out
}

// pruneDirs removes the folders the deletes left empty. One that is not
// empty after all stays, with a warning, and so do the folders above it.
func (r *runner) pruneDirs() {
	var kept []string
	for _, d := range r.job.PruneDirs {
		if slices.ContainsFunc(kept, func(k string) bool { return strings.HasPrefix(k, d+"/") }) {
			continue
		}
		r.between()
		err := r.c.RemoveDir(r.live, d)
		if err != nil && remote.Transient(err) && r.reconnect() == nil {
			if err = r.c.RemoveDir(r.live, d); errors.Is(err, fs.ErrNotExist) {
				err = nil // removed before the connection dropped
			}
		}
		if err != nil {
			kept = append(kept, d)
			r.warn("the folder %s was not removed: %v", d, err)
			continue
		}
		r.pruned = append(r.pruned, d)
	}
}

func (r *runner) between() {
	if r.job.Between != nil {
		r.job.Between(r.live)
	}
}

// put uploads item i's local file to dest and records what was written.
func (r *runner) put(i int, it Item, dest string) error {
	if dir := path.Dir(dest); dir != "." && dir != "/" {
		if err := r.c.MkdirAll(r.live, dir); err != nil {
			return err
		}
	}
	f, err := os.Open(it.Local)
	if err != nil {
		return err
	}
	defer f.Close()
	h := sha256.New()
	var sent int64
	rd := remote.WithProgress(io.TeeReader(f, h), func(n int64) {
		sent += n
		r.on(Event{Stage: StageUpload, Index: i, Item: it, Status: Running, Bytes: sent})
	})
	if err := r.c.Upload(r.live, rd, dest); err != nil {
		return err
	}
	var sum [32]byte
	copy(sum[:], h.Sum(nil))
	r.sums[it.Remote], r.sizes[it.Remote] = sum, sent
	return nil
}

// abortPhase1 removes temp files and folders created for them; nothing is
// live yet. Temp files it cannot remove are listed in r.left.
func (r *runner) abortPhase1(from int) {
	redialled, gone := false, false
	for k := 0; k < from && k < len(r.temps); k++ {
		if r.temps[k] == "" {
			continue
		}
		var err error
		if gone {
			err = errors.New("no connection")
		} else {
			err = r.c.Remove(r.live, r.temps[k])
		}
		if err != nil && remote.Transient(err) && !redialled {
			redialled = true
			if gone = r.reconnect() != nil; !gone {
				err = r.c.Remove(r.live, r.temps[k])
			}
		}
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			r.left = append(r.left, r.temps[k])
		}
	}
	r.removeNewDirs()
	r.skipFrom(0) // staged files were never live
}

func (r *runner) removeNewDirs() {
	dirs := r.job.Inspection.NewDirs
	for i := len(dirs) - 1; i >= 0; i-- {
		_ = r.c.RemoveDir(r.live, dirs[i])
	}
}

func (r *runner) skipFrom(from int) {
	for k := from; k < len(r.results); k++ {
		if r.results[k].Status == Queued || r.results[k].Status == Staged {
			r.emit(StageUpload, k, Skipped, 0, nil, 0)
		}
	}
}

// restore undoes the applied items in reverse order using the backup.
func (r *runner) restore(applied []int, failed int, cause error, stage Stage, out Outcome) Outcome {
	out.Err, out.Stage = cause, stage
	for k := len(applied) - 1; k >= 0; k-- {
		i := applied[k]
		it := r.results[i].Item
		r.emit(StageRestore, i, Running, 0, nil, 0)
		if err := r.undo(it); err != nil {
			out.RestoreErrs = append(out.RestoreErrs, fmt.Errorf("%s: %w", it.Rel, err))
			r.emit(StageRestore, i, Failed, 0, fmt.Errorf("restore failed: %w", err), 0)
			continue
		}
		if i != failed {
			r.emit(StageRestore, i, RolledBack, 0, nil, 0)
		}
	}
	if len(out.RestoreErrs) == 0 {
		r.removeNewDirs()
		if r.includesRemoved && r.job.IncludesRaw != nil {
			_ = r.store().WriteIncludes(r.live, r.job.IncludesRaw, r.tempID())
		}
	}
	for k := range r.results {
		if r.results[k].Status == Queued || r.results[k].Status == Staged {
			r.emit(stage, k, Skipped, 0, nil, 0)
		}
	}
	out.State = Restored
	if len(out.RestoreErrs) > 0 {
		out.State = Inconsistent
	}
	return out
}

func (r *runner) undo(it Item) error {
	st, _ := r.job.Inspection.State(it.Remote)
	if !st.Exists {
		if it.Op == Delete {
			return nil
		}
		if err := r.c.Remove(r.live, it.Remote); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		return nil
	}
	f, err := os.Open(filepath.Join(r.job.BackupDir, filepath.FromSlash(st.Saved)))
	if err != nil {
		return err
	}
	defer f.Close()
	if dir := path.Dir(it.Remote); dir != "." && dir != "/" {
		if err := r.c.MkdirAll(r.live, dir); err != nil {
			return err
		}
	}
	return meta.Put(r.live, r.c, f, it.Remote, r.tempID())
}

func (r *runner) store() meta.Store { return meta.Store{C: r.c, Root: r.job.RemoteRoot} }

// tempID is the run id when writes go through temp names, else "".
func (r *runner) tempID() string {
	if r.job.Temp {
		return r.runID
	}
	return ""
}

func (r *runner) writeMarker() error {
	job := r.job
	switch {
	case job.Marker != nil:
		r.emit(StageMarker, -1, Running, 0, nil, 0)
		if err := r.store().WriteMarker(r.live, job.Marker, r.tempID()); err != nil {
			return err
		}
		r.emit(StageMarker, -1, Done, 0, nil, 0)
	case job.RemoveMarker:
		return r.store().RemoveMarker(r.live)
	}
	return nil
}

// buildEntries records what the run will change, before it changes anything.
func (r *runner) buildEntries() {
	m, in := r.job.Manifest, r.job.Inspection
	m.Entries = nil
	for _, it := range r.job.Items() {
		st, _ := in.State(it.Remote)
		e := ManifestEntry{Path: it.Rel, Existed: st.Exists, Include: it.Include}
		if key, ok := includeKey(r.job.RemoteRoot, it.Remote); ok && r.job.Includes != nil {
			if _, rec := r.job.Includes.Files[key]; rec {
				e.Include = true
			}
		}
		switch {
		case it.Op == Delete:
			e.Action = ActionDelete
		case st.Exists:
			e.Action = ActionOverwrite
		default:
			e.Action = ActionCreate
		}
		if st.Exists {
			e.Size, e.SHA256, e.File = st.Size, hexSum(st.Sum), st.Saved
		}
		m.Entries = append(m.Entries, e)
	}
	m.CreatedDirs = append([]string(nil), in.NewDirs...)
}

func (r *runner) fillNewSums() {
	for i := range r.job.Manifest.Entries {
		e := &r.job.Manifest.Entries[i]
		if e.Action == ActionDelete {
			continue
		}
		rp := r.results[i].Item.Remote
		if sum, ok := r.sums[rp]; ok {
			e.NewSHA256, e.NewSize = hexSum(sum), r.sizes[rp]
		}
	}
}
