package deploy

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/rasalas/hoist/internal/meta"
	"github.com/rasalas/hoist/internal/remote"
	"github.com/rasalas/hoist/internal/task"
)

// The gate (ADR 024): every change to a server is Prepare → Authorize →
// Execute. A Prepared run exists only after inspection backed up what it
// touches; an Approval exists only after Authorize checked the selection,
// the arming of deletes, drift and the confirmation; Execute runs an
// Approval once.

// Spec describes a run before the server is inspected.
type Spec struct {
	// Strategy inspects and runs the change (ADR 027); nil means FilePhase.
	Strategy   Strategy
	Kind       string // manifest kind, e.g. KindDeploy
	Target     string
	Live       bool // a LIVE target: --yes does not confirm it
	RemoteRoot string
	Temp       bool // upload through temp names (two-phase)
	Backups    Backups
	Uploads    []Item // candidates; Local is the content source
	Deletes    []Item
	Base       BaseFunc // what the server should have before the run (nil: no drift check)
	// Pulled maps paths (relative to the live root) to the sha256 of the
	// server content hoist pull merged; the drift check accepts it (ADR 045).
	Pulled map[string]string
	// PulledCopy returns the kept server content with a sha256 of Pulled, to
	// accept it with other line endings (ADR 054).
	PulledCopy func(sum string) ([]byte, bool)

	// Manifest context.
	Commit, BaseCommit, RollsBack, Snapshot string
	PrevMarker                              []byte // deployed.json before the run, nil without one

	// Marker decides what a run of the selected uploads does to the deploy
	// marker: write data, remove it, or neither (nil Marker: leave it).
	Marker     func(MarkerInput) (data []byte, remove bool)
	RemoveDirs []string // removed, if empty, after a complete run
	Mkdirs     []string // folders to create in phase 2
	// ExtraDrift blocks the run unless forced, like a changed file.
	ExtraDrift []State
	// Conflicts says which uploads must not carry unresolved conflict markers
	// (ADR 058); nil checks none, for runs that put back what the server had.
	Conflicts func(Item) bool
	// Includes is the server's include manifest (nil without one) and
	// IncludesRaw its bytes. Prepare reads them unless IncludesKnown.
	Includes      *meta.Includes
	IncludesRaw   []byte
	IncludesKnown bool
	// Between runs between two remote steps of Execute, when the client is
	// idle (the deploy lock renews itself there).
	Between func(ctx context.Context)
	// RetryDelays are the waits between attempts after a lost connection; nil means DefaultRetryDelays.
	RetryDelays []time.Duration
	// CaseTwin, when set, reports whether a server file that differs from an
	// upload only in case is gone from the local tree; Prepare then pairs a
	// delete with the upload (ADR 032).
	CaseTwin func(rel string) bool
	// Release describes the release a release strategy builds or switches to.
	Release *ReleasePlan
	// Hooks runs tasks around the swap of a file-phase run (ADR 040).
	Hooks *Hooks
	// Task is a task run outside a deploy (hoist task run, ADR 043).
	Task *TaskRun
	// Docroot is a docroot change (hoist docroot, ADR 041).
	Docroot *DocrootChange
	// DeleteLimit asks for an extra confirmation of unusually many deletes (push, ADR 047).
	DeleteLimit *DeleteLimit
}

// TaskRun runs one task on the server once approved; it changes no file hoist tracks.
type TaskRun struct {
	Name string
	Run  func(ctx context.Context) []task.Result
	// Setup runs before the task and after it on every path (ADR 052).
	Setup *Setup
}

// PrepareTask prepares a task run: nothing is backed up, the inspection
// only records the live release a saved plan is checked against.
func PrepareTask(ctx context.Context, c remote.Client, spec Spec) (*Prepared, error) {
	if spec.Task == nil {
		return nil, errors.New("deploy: PrepareTask needs a task")
	}
	p := newPrepared(c, spec)
	p.insp = &Inspection{byRemote: map[string]int{}}
	if IsWholeRelease(spec.Strategy) {
		sc, err := shell(c)
		if err != nil {
			return nil, err
		}
		cur, err := readCurrent(ctx, sc, spec.RemoteRoot)
		if err != nil {
			return nil, err
		}
		p.insp.Release = &ReleaseState{Current: cur}
	}
	return p, nil
}

// runTask executes an approved task run.
func runTask(ctx context.Context, t *TaskRun) (out Outcome) {
	start := time.Now()
	if t.Setup != nil {
		defer func() {
			if err := t.Setup.Stop(context.WithoutCancel(ctx)); err != nil {
				out.Warnings = append(out.Warnings, err.Error())
			}
			out.Took = time.Since(start)
		}()
		if err := t.Setup.Start(ctx); err != nil {
			if ctx.Err() != nil {
				err = ctx.Err()
			}
			return Outcome{State: Unchanged, Stage: StageBeforeSwitch, Err: err}
		}
	}
	out = Outcome{State: Complete, Tasks: t.Run(ctx)}
	for _, r := range out.Tasks {
		if r.Status == task.Failed {
			out.State, out.Stage = TaskFailed, StageAfterSwitch
			out.Err = fmt.Errorf("task %s failed", r.Name)
			if r.Error != "" {
				out.Err = fmt.Errorf("task %s failed: %s", r.Name, r.Error)
			}
		}
	}
	out.Took = time.Since(start)
	return out
}

// MarkerInput is what a Spec.Marker decision can depend on.
type MarkerInput struct {
	Uploads   []Item // selected
	Planned   []Item // every upload of the prepared run
	Identical []Item // uploads the server already had
	LeftOut   []Item // risky uploads the gate left out on LIVE
	Deletes   []Item // selected deletes
	// PlannedDeletes are every delete candidate of the prepared run.
	PlannedDeletes []Item
	// Confirm says how the run was confirmed.
	Confirm  ConfirmKind
	BackupID string
}

// Prepared is an inspected run. Only Prepare, PrepareDirs and
// PrepareLeftovers create one.
type Prepared struct {
	id        string
	strategy  Strategy
	c         remote.Client
	spec      Spec
	insp      *Inspection
	uploads   []Item
	deletes   []Item
	identical []Item
	leftovers []remote.Entry // hoist clean: temp files to remove
	backupID  string
	backupDir string

	mu       sync.Mutex
	executed bool
	kept     bool
	newSums  map[[32]byte]bool // content of the release's new files, for MassDelete
}

// Prepare backs up every server file the candidates touch into a new backup
// folder, compares them with spec.Base and drops uploads the server already has.
func Prepare(ctx context.Context, c remote.Client, spec Spec, progress func(done, total int)) (*Prepared, error) {
	p := newPrepared(c, spec)
	if spec.Strategy != nil {
		p.strategy = spec.Strategy
	}
	if !spec.IncludesKnown && !IsWholeRelease(p.strategy) {
		m, raw, err := meta.Store{C: c, Root: spec.RemoteRoot}.ReadIncludes(ctx)
		if raw == nil && err != nil {
			return nil, err
		}
		p.spec.Includes, p.spec.IncludesRaw, p.spec.IncludesKnown = m, raw, true
	}
	if err := p.createBackup(); err != nil {
		return nil, err
	}
	in, err := p.strategy.Prepare(ctx, c, spec, p.backupDir, progress)
	if err != nil {
		p.Discard()
		return nil, err
	}
	if len(spec.Mkdirs) > 0 {
		// Folders a rollback recreates; the backup records the missing ones.
		dirs, err := InspectDirs(ctx, c, spec.Mkdirs)
		if err != nil {
			p.Discard()
			return nil, err
		}
		for _, d := range dirs.NewDirs {
			if !slices.Contains(in.NewDirs, d) {
				in.NewDirs = append(in.NewDirs, d)
			}
		}
		sort.Strings(in.NewDirs) // parents first
	}
	if err := in.findConflicts(spec.Conflicts); err != nil {
		p.Discard()
		return nil, err
	}
	p.insp = in
	for _, it := range spec.Uploads {
		if st, _ := in.State(it.Remote); st.Same {
			p.identical = append(p.identical, it)
			if st.Saved != "" {
				_ = os.Remove(filepath.Join(p.backupDir, filepath.FromSlash(st.Saved))) // unchanged, not worth keeping
			}
			continue
		}
		p.uploads = append(p.uploads, it)
	}
	p.deletes = append(append(append([]Item(nil), spec.Deletes...), in.Paired...), in.Implied...)
	return p, nil
}

// PrepareDirs checks the folders in spec.Mkdirs. The backup records the
// missing levels, so a rollback removes them while they are empty.
func PrepareDirs(ctx context.Context, c remote.Client, spec Spec) (*Prepared, error) {
	in, err := InspectDirs(ctx, c, spec.Mkdirs)
	if err != nil {
		return nil, err
	}
	if len(in.NewDirs) == 0 {
		return nil, fmt.Errorf("%s already exists", strings.Join(spec.Mkdirs, ", "))
	}
	p := newPrepared(c, spec)
	if err := p.createBackup(); err != nil {
		return nil, err
	}
	p.insp = in
	return p, nil
}

// PrepareLeftovers finds temp files of interrupted runs below dir for hoist
// clean. Nothing is backed up: they were never live.
func PrepareLeftovers(ctx context.Context, c remote.Client, spec Spec, dir string, skip func(rel string, isDir bool) bool) (*Prepared, error) {
	found, err := meta.FindLeftovers(ctx, c, spec.RemoteRoot, dir, skip)
	if err != nil {
		return nil, err
	}
	p := newPrepared(c, spec)
	p.insp = &Inspection{byRemote: map[string]int{}}
	p.leftovers = found
	for _, e := range found {
		p.insp.Leftovers = append(p.insp.Leftovers, e.Path)
	}
	return p, nil
}

// newPrepared starts a run on FilePhase; Prepare switches to spec.Strategy.
// Folders and leftovers are plain file operations, whatever the target deploys with.
func newPrepared(c remote.Client, spec Spec) *Prepared {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return &Prepared{id: hex.EncodeToString(b[:]), strategy: FilePhase{}, c: c, spec: spec}
}

func (p *Prepared) createBackup() error {
	id, dir, err := p.spec.Backups.Create(time.Now(), p.spec.Target)
	if err != nil {
		return fmt.Errorf("create backup folder: %w", err)
	}
	p.backupID, p.backupDir = id, dir
	return nil
}

// Uploads are the candidate uploads the server does not have yet.
func (p *Prepared) Uploads() []Item { return p.uploads }

// Paired are the deletes Prepare added for stale case twins on the server.
func (p *Prepared) Paired() []Item { return p.insp.Paired }

// CaseClashes name paths the server would end up with that differ only in case.
func (p *Prepared) CaseClashes() []string { return p.insp.CaseClashes }

// Deletes are the delete candidates.
func (p *Prepared) Deletes() []Item { return p.deletes }

// Identical are uploads the server already has; they are not run.
func (p *Prepared) Identical() []Item { return p.identical }

// LeftoverEntries are the temp files hoist clean found.
func (p *Prepared) LeftoverEntries() []remote.Entry { return p.leftovers }

// Leftovers are temp files of interrupted runs next to the items (or found by hoist clean).
func (p *Prepared) Leftovers() []string { return p.insp.Leftovers }

// EmptiedDirs are the folders running ups and dels would leave empty and
// remove, deepest first (see Inspection.EmptiedDirs).
func (p *Prepared) EmptiedDirs(ups, dels []Item) []string {
	return p.insp.EmptiedDirs(p.spec.RemoteRoot, ups, dels, nil, p.spec.Mkdirs)
}

// NewDirs are the folders the run creates, parents first.
func (p *Prepared) NewDirs() []string { return p.insp.NewDirs }

// State is what the inspection found for an item.
func (p *Prepared) State(it Item) State {
	st, _ := p.insp.State(it.Remote)
	return st
}

// Drift lists what blocks a selection unless forced.
func (p *Prepared) Drift(ups, dels []Item) []State {
	return append(append(p.insp.Drifted(append(append([]Item{}, ups...), dels...)), p.spec.ExtraDrift...), p.insp.ExtraDrift...)
}

// AcceptPulled records that hoist pull merged the server copy the
// inspection saw into the upload's local file: that copy is no longer drift.
// It refuses a server copy other than the one inspected (ADR 045).
func (p *Prepared) AcceptPulled(it Item, sum [32]byte) error {
	i, ok := p.insp.byRemote[it.Remote]
	if !ok || !slices.Contains(p.uploads, it) {
		return fmt.Errorf("deploy: %s is not an upload of this run", it.Rel)
	}
	st := &p.insp.States[i]
	if !st.Exists || st.Sum != sum {
		return fmt.Errorf("deploy: %s on the server is not the copy the inspection saw", it.Rel)
	}
	st.Drift, st.Pulled = "", true
	if p.spec.Conflicts != nil && p.spec.Conflicts(it) {
		return st.scan() // the merge rewrote the file
	}
	return nil
}

// Release is what a release strategy found on the server; nil otherwise.
func (p *Prepared) Release() *ReleaseState {
	if p == nil || p.insp == nil {
		return nil
	}
	return p.insp.Release
}

// Spec is what the run was prepared from.
func (p *Prepared) Spec() Spec { return p.spec }

// Strategy is what inspected the run and will execute it.
func (p *Prepared) Strategy() Strategy { return p.strategy }

// BackupID names the backup folder ("" for hoist clean).
func (p *Prepared) BackupID() string { return p.backupID }

// BackupDir is the backup folder.
func (p *Prepared) BackupDir() string { return p.backupDir }

// Executed reports whether Execute ran this run.
func (p *Prepared) Executed() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.executed
}

// Kept reports whether the run changed the server, so its backup stays.
func (p *Prepared) Kept() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.kept
}

// Discard removes the backup folder unless a run changed the server.
func (p *Prepared) Discard() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.backupDir != "" && !p.kept {
		_ = os.RemoveAll(p.backupDir)
	}
}

// ConfirmKind says how a run was confirmed.
type ConfirmKind int

const (
	// ConfirmNone: nobody confirmed yet; Check passes, Authorize refuses.
	ConfirmNone ConfirmKind = iota
	// ConfirmInteractive: a person chose the primary button or answered yes in a terminal.
	ConfirmInteractive
	// ConfirmYes: --yes, which confirms staging and dev targets only.
	ConfirmYes
	// ConfirmPlan: --apply with a saved plan, re-validated against the inspection.
	ConfirmPlan
)

// Request is what the caller asks Authorize to approve.
type Request struct {
	Uploads []Item // selected uploads; each must belong to the prepared run
	Deletes []Item // selected deletes; dropped unless Armed
	Armed   bool   // deletes take part: --delete, d, or a command whose deletes are its purpose
	Force   bool   // drift does not block
	// AllowRisky lets risky uploads run on LIVE; without it they are left out.
	AllowRisky bool
	// AllowConflicts uploads files with unresolved conflict markers
	// (--allow-conflict-markers, ADR 058); Force does not.
	AllowConflicts bool
	Clean          bool // remove the leftovers found next to the items first
	// Leftovers selects which leftovers to remove with Clean; nil means all.
	Leftovers []string
	Confirm   ConfirmKind
	Plan      *SavedPlan // ConfirmPlan: what --plan stored
	// AllowMassDelete confirms more deletes than the target's limit: m in
	// the review or --allow-mass-delete (ADR 047).
	AllowMassDelete bool
}

// Errors of the gate. The command maps them to exit codes.
var (
	ErrUnconfirmed = errors.New("the run was not confirmed")                   // exit 2
	ErrYesOnLive   = errors.New("--yes only confirms staging and dev targets") // exit 2
	// ErrPersonOnly: the run cannot be undone, so only a person confirms it (exit 2).
	ErrPersonOnly   = errors.New("only a person in a terminal can confirm this run")
	ErrNotApproved  = errors.New("deploy: Execute needs an approval from Authorize")
	ErrApprovalUsed = errors.New("deploy: this run was already executed")
)

// DriftError lists files that changed on the server (exit 3).
type DriftError struct{ States []State }

func (e *DriftError) Error() string {
	return fmt.Sprintf("%d %s changed on the server", len(e.States), map[bool]string{true: "file", false: "files"}[len(e.States) == 1])
}

// PlanStaleError means the local side no longer matches a saved plan (exit 2).
type PlanStaleError struct{ ID, Reason string }

func (e *PlanStaleError) Error() string {
	return fmt.Sprintf("plan %s is out of date: %s; nothing was changed. Run --plan again.", e.ID, e.Reason)
}

// PlanDriftError means the server changed since a plan was saved (exit 3).
type PlanDriftError struct{ ID, Reason string }

func (e *PlanDriftError) Error() string {
	return "the server changed since plan " + e.ID + ": " + e.Reason
}

// CanConfirm reports whether kind can confirm a run on a target before
// anything is prepared: --yes never confirms LIVE.
func CanConfirm(live bool, kind ConfirmKind) error {
	switch kind {
	case ConfirmInteractive, ConfirmPlan:
		return nil
	case ConfirmYes:
		if live {
			return ErrYesOnLive
		}
		return nil
	}
	return ErrUnconfirmed
}

// Checked is a selection that passed Check: it belongs to the run, deletes
// are armed, and drift is absent or forced.
type Checked struct {
	Uploads, Deletes []Item
	Leftovers        []string // removed first; empty unless Clean
	Forced           []State  // drift that --force overrides
	RiskyLeftOut     []Item   // risky uploads of a LIVE run that do not run
	// PruneDirs are the folders the deletes of include files and ignored copies leave empty, deepest first.
	PruneDirs []string

	allowConflicts bool
}

// Check applies the rules that do not depend on confirmation: every item
// belongs to the prepared run, deletes are dropped unless armed, and drift
// blocks unless forced. A plan request is validated against the inspection first.
func (p *Prepared) Check(req Request) (Checked, error) {
	if req.Confirm == ConfirmPlan {
		if req.Plan == nil {
			return Checked{}, errors.New("deploy: a plan confirmation needs the saved plan")
		}
		ups, dels, leftovers, err := p.matchPlan(req.Plan, req.Armed)
		if err != nil {
			return Checked{}, err
		}
		req.Uploads, req.Deletes = ups, dels
		if p.leftovers != nil {
			req.Leftovers = leftovers
		}
		req.AllowMassDelete = req.Plan.AllowMassDelete
	}
	if IsWholeRelease(p.strategy) {
		// A release takes every change; deletes are implied (ADR 039).
		req.Uploads, req.Deletes, req.Armed = p.uploads, p.deletes, true
	}
	var ch Checked
	var err error
	if ch.Uploads, err = p.subset("upload", req.Uploads, p.uploads); err != nil {
		return Checked{}, err
	}
	if p.spec.Live {
		if !req.AllowRisky {
			ch.Uploads, _ = splitRisky(ch.Uploads)
		}
		// Deselected in the review counts as left out too: neither makes the deploy partial.
		_, risky := splitRisky(p.uploads)
		for _, it := range risky {
			if !slices.Contains(ch.Uploads, it) {
				ch.RiskyLeftOut = append(ch.RiskyLeftOut, it)
			}
		}
	}
	dels := req.Deletes
	if !req.Armed {
		dels = casePairs(dels) // deletes of case-only renames need no arming
	}
	if req.Confirm != ConfirmInteractive && !IsWholeRelease(p.strategy) {
		dels = withoutByHand(dels) // only a person deletes files uploaded uncommitted or no longer in git
	}
	if ch.Deletes, err = p.subset("delete", dels, p.deletes); err != nil {
		return Checked{}, err
	}
	ch.Deletes = withPartners(ch.Deletes, ch.Uploads)
	if req.Clean {
		ch.Leftovers = p.insp.Leftovers
		if req.Leftovers != nil {
			ok := map[string]bool{}
			for _, l := range p.insp.Leftovers {
				ok[l] = true
			}
			ch.Leftovers = nil
			for _, l := range req.Leftovers {
				if !ok[l] {
					return Checked{}, fmt.Errorf("deploy: %s is not a leftover of this run", l)
				}
				ch.Leftovers = append(ch.Leftovers, l)
			}
		}
	}
	if bad := p.Conflicts(ch.Uploads); len(bad) > 0 && !req.AllowConflicts {
		return Checked{}, &ConflictError{Files: bad}
	}
	ch.allowConflicts = req.AllowConflicts
	if drift := p.Drift(ch.Uploads, ch.Deletes); len(drift) > 0 {
		if !req.Force {
			return Checked{}, &DriftError{States: drift}
		}
		ch.Forced = drift
	}
	if md := p.MassDelete(ch.Deletes); md.Over && !req.AllowMassDelete {
		return Checked{}, &MassDeleteError{MassDelete: md}
	}
	ch.PruneDirs = p.insp.EmptiedDirs(p.spec.RemoteRoot, ch.Uploads, ch.Deletes, ch.Leftovers, p.spec.Mkdirs)
	return ch, nil
}

// withoutByHand drops the deletes only a person may select (Item.ByHand).
func withoutByHand(items []Item) []Item {
	var out []Item
	for _, it := range items {
		if !it.ByHand() {
			out = append(out, it)
		}
	}
	return out
}

// splitRisky separates risky uploads from the rest.
func splitRisky(ups []Item) (keep, risky []Item) {
	for _, it := range ups {
		if it.Risky != "" {
			risky = append(risky, it)
		} else {
			keep = append(keep, it)
		}
	}
	return keep, risky
}

// subset keeps the prepared items named in sel, in prepared order.
func (p *Prepared) subset(what string, sel, all []Item) ([]Item, error) {
	byRemote := map[string]Item{}
	for _, it := range all {
		byRemote[it.Remote] = it
	}
	want := map[string]bool{}
	for _, it := range sel {
		if prep, ok := byRemote[it.Remote]; !ok || prep != it {
			return nil, fmt.Errorf("deploy: %s %s is not part of the prepared run", what, it.Rel)
		}
		want[it.Remote] = true
	}
	var out []Item
	for _, it := range all {
		if want[it.Remote] {
			out = append(out, it)
		}
	}
	return out, nil
}

// Approval lets Execute run one prepared selection once.
type Approval struct{ s *sealed }

type sealed struct {
	prep     *Prepared
	ch       Checked
	confirm  ConfirmKind
	used     bool
	metaOnly bool // only hoist's own files in .hoist/ change
}

// Confirmed says how the run was confirmed.
func (a Approval) Confirmed() ConfirmKind {
	if a.s == nil {
		return ConfirmNone
	}
	return a.s.confirm
}

// Leftovers are the approved temp files hoist clean removes.
func (a Approval) Leftovers() []string {
	if a.s == nil {
		return nil
	}
	return a.s.ch.Leftovers
}

// Forced is the drift the approval overrides with --force.
func (a Approval) Forced() []State {
	if a.s == nil {
		return nil
	}
	return a.s.ch.Forced
}

// RiskyLeftOut are the risky uploads the approval leaves out.
func (a Approval) RiskyLeftOut() []Item {
	if a.s == nil {
		return nil
	}
	return a.s.ch.RiskyLeftOut
}

// PruneDirs are the empty folders the approval removes after the deletes.
func (a Approval) PruneDirs() []string {
	if a.s == nil {
		return nil
	}
	return a.s.ch.PruneDirs
}

// Selection is what the approval runs.
func (a Approval) Selection() (ups, dels []Item) {
	if a.s == nil {
		return nil, nil
	}
	return a.s.ch.Uploads, a.s.ch.Deletes
}

// Authorize checks req (see Check) and the confirmation: an interactive
// confirmation or a matching saved plan confirms any target, --yes only
// staging and dev.
func Authorize(p *Prepared, req Request) (Approval, error) {
	if p == nil || p.insp == nil {
		return Approval{}, errors.New("deploy: nothing was prepared")
	}
	ch, err := p.Check(req)
	if err != nil {
		return Approval{}, err
	}
	if err := CanConfirm(p.spec.Live, req.Confirm); err != nil {
		return Approval{}, err
	}
	if d := p.spec.Docroot; d != nil && d.Remove && req.Confirm != ConfirmInteractive {
		return Approval{}, ErrPersonOnly
	}
	return Approval{s: &sealed{prep: p, ch: ch, confirm: req.Confirm}}, nil
}

// IncludesPending reports whether the inspection found include files the
// server already has but the include manifest does not record, so running
// nothing would still update the manifest.
func (p *Prepared) IncludesPending() bool {
	if p == nil || p.insp == nil {
		return false
	}
	for _, it := range p.identical {
		if !it.Include {
			continue
		}
		key, ok := includeKey(p.spec.RemoteRoot, it.Remote)
		if !ok {
			continue
		}
		st := p.State(it)
		e, rec := p.spec.Includes.Lookup(key)
		if !rec || e.SHA256 != hexSum(st.Sum) || e.Size != st.Size {
			return true
		}
	}
	return false
}

// AuthorizeMeta approves running none of the prepared changes and only
// recording what the inspection verified: the include manifest, and the
// deploy marker when Spec.Marker returns one for the empty selection (the
// overlay, ADR 036). It changes no site file, so it needs no confirmation.
func AuthorizeMeta(p *Prepared) (Approval, error) {
	if p == nil || p.insp == nil {
		return Approval{}, errors.New("deploy: nothing was prepared")
	}
	return Approval{s: &sealed{prep: p, metaOnly: true}}, nil
}

// Execute runs an approved selection with the client it was inspected
// with. It consumes the approval and the prepared run; a run that left the
// server unchanged drops its backup folder.
func Execute(ctx context.Context, a Approval, on func(Event)) Outcome {
	if a.s == nil || a.s.prep == nil {
		return Outcome{State: Unchanged, Err: ErrNotApproved}
	}
	p := a.s.prep
	p.mu.Lock()
	if a.s.used || p.executed {
		p.mu.Unlock()
		return Outcome{State: Unchanged, Err: ErrApprovalUsed}
	}
	a.s.used, p.executed = true, true
	p.mu.Unlock()

	s, ch := p.spec, a.s.ch
	if s.Task != nil {
		return runTask(ctx, s.Task)
	}
	if s.Docroot != nil {
		return p.runDocroot(ctx)
	}
	j := &Job{RemoteRoot: s.RemoteRoot, Uploads: ch.Uploads, Deletes: ch.Deletes, Temp: s.Temp, Inspection: p.insp,
		BackupDir: p.backupDir, Leftovers: ch.Leftovers, RemoveDirs: s.RemoveDirs, Mkdirs: s.Mkdirs, PruneDirs: ch.PruneDirs, approved: true,
		Includes: s.Includes, IncludesRaw: s.IncludesRaw, Identical: p.identical, Between: s.Between, RetryDelays: s.RetryDelays,
		LeftOut: ch.RiskyLeftOut, Release: s.Release, Hooks: s.Hooks}
	if !ch.allowConflicts {
		j.Conflicts = s.Conflicts
	}
	if a.s.metaOnly && IsWholeRelease(p.strategy) {
		return Outcome{State: Unchanged, Err: errors.New("deploy: a release target has nothing to record without a release")}
	}
	if a.s.metaOnly {
		j.RemoveDirs, j.Mkdirs, j.Leftovers, j.PruneDirs = nil, nil, nil, nil
		if s.Marker != nil {
			j.Marker, _ = s.Marker(MarkerInput{Planned: p.uploads, Identical: p.identical, PlannedDeletes: p.deletes})
		}
		out := p.strategy.Execute(ctx, p.c, j, on)
		out.Marker = j.Marker
		out.MarkerChanged = out.State == Complete && j.Marker != nil
		p.Discard()
		return out
	}
	if p.backupDir != "" {
		j.Manifest = &Manifest{ID: p.backupID, Kind: s.Kind, Target: s.Target, RemoteRoot: s.RemoteRoot, CreatedAt: time.Now().UTC().Truncate(time.Second),
			Commit: s.Commit, Base: s.BaseCommit, RollsBack: s.RollsBack, Snapshot: s.Snapshot, HadMarker: s.PrevMarker != nil, PreviousMarker: s.PrevMarker}
		if name := p.strategy.Name(); name != FilePhaseName {
			j.Manifest.Strategy = name
		}
	}
	if s.Marker != nil {
		j.Marker, j.RemoveMarker = s.Marker(MarkerInput{Uploads: ch.Uploads, Planned: p.uploads, Identical: p.identical, LeftOut: ch.RiskyLeftOut,
			Deletes: ch.Deletes, PlannedDeletes: p.deletes, Confirm: a.s.confirm, BackupID: p.backupID})
	}
	out := p.strategy.Execute(ctx, p.c, j, on)
	out.Marker = j.Marker
	out.MarkerChanged = (out.State == Complete || out.State == TaskFailed) && (j.Marker != nil || j.RemoveMarker)
	p.mu.Lock()
	p.kept = out.State != Unchanged
	p.mu.Unlock()
	if !p.Kept() {
		p.Discard()
	}
	return out
}

// SavedPlan is the part of a saved plan the gate re-validates at --apply.
type SavedPlan struct {
	ID        string
	Uploads   []PlanItem
	Deletes   []PlanItem
	Identical []PlanItem
	Armed     bool
	Marker    string // sha256 of deployed.json, "" without one
	Includes  string // sha256 of includes.json, "" without one
	// CurrentRelease is the release current pointed at (releases).
	CurrentRelease string
	Docroot        string // what was at the docroot (hoist docroot)
	// AllowMassDelete: --plan was given --allow-mass-delete.
	AllowMassDelete bool
}

// PlanItem is one file of a saved plan: its local content and the server
// state it was checked against.
type PlanItem struct {
	Path   string     `json:"path"`
	Remote string     `json:"remote"`
	Local  string     `json:"local_sha256,omitempty"`
	Server PlanServer `json:"server"`
}

// PlanServer is a server file as a plan saw it.
type PlanServer struct {
	Exists bool   `json:"exists"`
	Size   int64  `json:"size,omitempty"`
	Sum    string `json:"sha256,omitempty"`
}

// Snapshot records the prepared run for --plan.
func (p *Prepared) Snapshot(armed bool) (SavedPlan, error) {
	sp := SavedPlan{Armed: armed, Marker: MarkerSum(p.spec.PrevMarker), Includes: MarkerSum(p.spec.IncludesRaw)}
	if rs := p.Release(); rs != nil {
		sp.CurrentRelease = rs.Current
	}
	if p.insp != nil {
		sp.Docroot = p.insp.Docroot
	}
	var err error
	if sp.Uploads, err = p.planItems(p.uploads); err != nil {
		return sp, err
	}
	if sp.Deletes, err = p.planItems(p.deletes); err != nil {
		return sp, err
	}
	if sp.Identical, err = p.planItems(p.identical); err != nil {
		return sp, err
	}
	for _, e := range p.leftovers {
		rel, _ := remote.Rel(p.spec.RemoteRoot, e.Path)
		sp.Deletes = append(sp.Deletes, PlanItem{Path: rel, Remote: e.Path, Server: PlanServer{Exists: true, Size: e.Size}})
	}
	return sp, nil
}

// MarkerSum is the sha256 of a deploy marker as stored, "" without one.
func MarkerSum(raw []byte) string {
	if raw == nil {
		return ""
	}
	return hexSum(sha256.Sum256(raw))
}

func (p *Prepared) planItems(items []Item) ([]PlanItem, error) {
	out := []PlanItem{}
	for _, it := range items {
		pi := PlanItem{Path: it.Rel, Remote: it.Remote}
		if it.Op == Upload && it.Local != "" {
			_, sum, err := hashFile(it.Local)
			if err != nil {
				return nil, err
			}
			pi.Local = hexSum(sum)
		}
		if st := p.State(it); st.Exists {
			pi.Server = PlanServer{Exists: true, Size: st.Size, Sum: hexSum(st.Sum)}
		}
		out = append(out, pi)
	}
	return out, nil
}

// matchPlan compares the inspection with a saved plan and returns the
// plan's selection. The local side must match exactly (exit 2), the server
// must not have changed (exit 3).
func (p *Prepared) matchPlan(sp *SavedPlan, armed bool) (ups, dels []Item, leftovers []string, err error) {
	stale := func(f string, a ...any) error { return &PlanStaleError{ID: sp.ID, Reason: fmt.Sprintf(f, a...)} }
	if p.leftovers != nil {
		// hoist clean plans only server files, so any difference is a server change.
		stale = func(f string, a ...any) error { return &PlanDriftError{ID: sp.ID, Reason: fmt.Sprintf(f, a...)} }
	}
	if armed != sp.Armed {
		return nil, nil, nil, stale("deletes were armed differently")
	}
	cur, err := p.Snapshot(armed)
	if err != nil {
		return nil, nil, nil, err
	}
	// Which files are candidates depends only on the local side; whether one
	// is identical on the server is covered by the server states below.
	all := append(append(append([]PlanItem{}, cur.Uploads...), cur.Deletes...), cur.Identical...)
	want := append(append(append([]PlanItem{}, sp.Uploads...), sp.Deletes...), sp.Identical...)
	if msg := diffPlanItems(want, all, func(i PlanItem) string { return i.Path + "\x00" + i.Remote }); msg != "" {
		return nil, nil, nil, stale("the files differ (%s)", msg)
	}
	if msg := diffPlanItems(want, all, func(i PlanItem) string { return i.Path + "\x00" + i.Local }); msg != "" {
		return nil, nil, nil, stale("local content changed (%s)", msg)
	}
	if cur.Marker != sp.Marker && p.leftovers == nil {
		return nil, nil, nil, &PlanDriftError{ID: sp.ID, Reason: "the deploy marker changed"}
	}
	if cur.CurrentRelease != sp.CurrentRelease {
		return nil, nil, nil, &PlanDriftError{ID: sp.ID, Reason: fmt.Sprintf("current points at release %q, the plan saw %q", cur.CurrentRelease, sp.CurrentRelease)}
	}
	if cur.Docroot != sp.Docroot {
		return nil, nil, nil, &PlanDriftError{ID: sp.ID, Reason: fmt.Sprintf("the docroot is %s now, the plan saw %s", cur.Docroot, sp.Docroot)}
	}
	if cur.Includes != sp.Includes && p.leftovers == nil {
		return nil, nil, nil, &PlanDriftError{ID: sp.ID, Reason: "the include manifest changed"}
	}
	if msg := diffPlanItems(want, all, func(i PlanItem) string {
		return i.Path + "\x00" + fmt.Sprint(i.Server.Exists, i.Server.Size, i.Server.Sum)
	}); msg != "" {
		return nil, nil, nil, &PlanDriftError{ID: sp.ID, Reason: msg}
	}
	pick := func(items []Item, saved []PlanItem) []Item {
		ok := map[string]bool{}
		for _, s := range saved {
			ok[s.Remote] = true
		}
		var out []Item
		for _, it := range items {
			if ok[it.Remote] {
				out = append(out, it)
			}
		}
		return out
	}
	ups = pick(p.uploads, sp.Uploads)
	dels = pick(p.deletes, sp.Deletes)
	if !sp.Armed {
		dels = casePairs(dels)
	}
	for _, i := range sp.Deletes {
		if p.leftovers != nil {
			leftovers = append(leftovers, i.Remote)
		}
	}
	return ups, dels, leftovers, nil
}

// diffPlanItems compares two item lists by key and names the first differences.
func diffPlanItems(want, got []PlanItem, key func(PlanItem) string) string {
	a, b := map[string]string{}, map[string]string{}
	for _, i := range want {
		a[key(i)] = i.Path
	}
	for _, i := range got {
		b[key(i)] = i.Path
	}
	var diff []string
	for k, path := range a {
		if _, ok := b[k]; !ok {
			diff = append(diff, path)
		}
	}
	for k, path := range b {
		if _, ok := a[k]; !ok {
			diff = append(diff, path)
		}
	}
	if len(diff) == 0 {
		return ""
	}
	sort.Strings(diff)
	var uniq []string
	for i, v := range diff {
		if i == 0 || v != diff[i-1] {
			uniq = append(uniq, v)
		}
	}
	if len(uniq) > 3 {
		return strings.Join(uniq[:3], ", ") + fmt.Sprintf(" and %d more", len(uniq)-3)
	}
	return strings.Join(uniq, ", ")
}
