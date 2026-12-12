package app

import (
	"time"

	"github.com/rasalas/hoist/internal/config"
	"github.com/rasalas/hoist/internal/deploy"
	"github.com/rasalas/hoist/internal/meta"
	"github.com/rasalas/hoist/internal/snapshot"
	"github.com/rasalas/hoist/internal/task"
)

// The documents of Report events. The JSON presenter turns them into
// schema 1 (--json), the porcelain presenter prints a StatusReport.

// Base is the base a plan compared with.
type Base struct {
	Mode    string // marker, ref, date, merge-base, paths, all
	Ref     string
	Commit  string
	Head    string
	Commits int
	Exact   bool
}

// PlanReport is what status, push and rollback planned.
type PlanReport struct {
	Command        string
	Target         *config.Target
	Base           *Base // nil when the run has no git base (rollback, restore, mark)
	MarkerChecked  bool
	Marker         *meta.Marker
	Uploads        []deploy.Item
	Deletes        []deploy.Item
	Skipped        []deploy.Skip
	Includes       []deploy.Item
	IncludeChanges int
	// IncludeCheck says how include files were compared; nil when they were not.
	IncludeCheck *IncludeCheck
	// Lock is the deploy lock another run holds, nil when there is none.
	Lock *meta.Lock
	// CaseClashes name paths the server would end up with that differ only in case.
	CaseClashes []string
	// Overlay are the uploads and deletes added for paths the marker records
	// as uploaded uncommitted (ADR 036).
	Overlay []deploy.Item
	// Conflicts are planned uploads with unresolved conflict markers (ADR 058).
	Conflicts []ConflictFile
}

// StatusReport is the result of hoist status.
type StatusReport struct {
	PlanReport
	// Release is the live release of a release target and ReleaseRecord its record.
	Release       string
	ReleaseRecord *meta.ReleaseRecord
	// Tasks are the configured tasks per hook.
	Tasks map[string][]string
}

// Drift is a file that changed on the server.
type Drift struct{ Path, Reason string }

// SavedRef points at a plan stored by --plan.
type SavedRef struct {
	ID        string
	ExpiresAt time.Time
	Path      string // relative to the project root, slash-separated
}

// RunReport is the result of push, rollback, restore, mark and clean --ignored.
type RunReport struct {
	PlanReport
	Result        string // complete, unchanged, restored, inconsistent, marker-failed, drift, conflict, nothing, planned, dry-run, mismatch, error
	ExitCode      int
	Backup        string
	RollsBack     string
	Snapshot      string
	MarkerWritten bool
	Written       *meta.Marker
	// IncludesWritten is set when the run wrote the include manifest.
	IncludesWritten bool
	Drift           []Drift
	Identical       []string
	Files           []deploy.Result
	Leftovers       []string
	Cleaned         []string
	Error           string
	RestoreErrors   []string
	Warnings        []string
	Saved           *SavedRef // --plan
	PlanID          string    // --apply
	Commit          string    // hoist mark
	Verify          *VerifyReport
	// RiskyLeftOut are risky uploads left out on LIVE (ADR 033).
	RiskyLeftOut []string
	// RemovedDirs are empty folders the run removed after include deletes, below the remote root.
	RemovedDirs []string
	// Release targets (ADR 039): the release current points at after and
	// before the run, the tasks that ran and the old releases removed.
	Release, PreviousRelease string
	Tasks                    []task.Result
	Pruned                   []string
	// Steps are the finished steps of a release run besides the tasks.
	Steps []deploy.Step
	// MassDelete is set when the run deletes more than the target's limit (ADR 047).
	MassDelete *MassDeleteReport
	// LineEndings are the planned paths whose server copy differs from what
	// was expected only in line endings, which is not drift (ADR 054).
	LineEndings []string
}

// MassDeleteReport describes deletes over the target's limit.
type MassDeleteReport struct {
	Count, Total, Percent int
	Folders               string // per top folder, the largest first
	Allowed               bool   // m in the review, --allow-mass-delete or the saved plan
}

// VerifyReport is the result of hoist verify (and the check of hoist mark).
type VerifyReport struct {
	Target   *config.Target
	Ref      string
	Commit   string
	Scope    string // all, range, paths
	Base     *Base
	Fast     bool
	Checked  int
	Result   string // match, mismatch, error
	ExitCode int
	Problems []deploy.Check
	Extra    []deploy.Check
	// Overlay are files that differ from the commit but hold what the
	// marker records as uploaded uncommitted (ADR 036); they are not mismatches.
	Overlay []deploy.Check
	// LineEndings are files that differ only in line endings (ADR 054); they are not mismatches.
	LineEndings []deploy.Check
	// Ignored are files from git the target ignores and the server still has
	// (--extra, ADR 055); they are not mismatches.
	Ignored   []deploy.Check
	ExtraDone bool
	Error     string
}

// BackupList is hoist rollback --list.
type BackupList struct {
	Dir     string
	Backups []*deploy.Manifest
}

// SnapshotList is hoist backup --list.
type SnapshotList struct {
	Store     snapshot.Store
	Snapshots []*snapshot.Manifest
}

// SnapshotReport is the result of hoist backup.
type SnapshotReport struct {
	Target   *config.Target
	Result   string // complete, incomplete, interrupted, error
	ExitCode int
	Store    snapshot.Store
	Snapshot *snapshot.Manifest // nil when none was written
	Error    string
}

// PruneReport is hoist backup --prune.
type PruneReport struct {
	Target  string
	Removed []string
	Keep    int
}
