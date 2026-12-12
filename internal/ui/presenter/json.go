package presenter

import (
	"encoding/json"
	"io"
	"time"

	"github.com/rasalas/hoist/internal/app"
	"github.com/rasalas/hoist/internal/config"
	"github.com/rasalas/hoist/internal/deploy"
	"github.com/rasalas/hoist/internal/gitdiff"
	"github.com/rasalas/hoist/internal/meta"
	"github.com/rasalas/hoist/internal/snapshot"
	"github.com/rasalas/hoist/internal/task"
)

// Schema versions the --json output. Fields are only ever added.
const Schema = 1

// jsonOut writes the result document on stdout and lines, warnings and
// failures on stderr. Cards, spinners and progress are left out.
type jsonOut struct {
	quiet
	doc io.Writer
}

func (j *jsonOut) Emit(e app.Event) {
	if r, ok := e.(app.Report); ok {
		if v := jsonDoc(r.Doc); v != nil {
			enc := json.NewEncoder(j.doc)
			enc.SetIndent("", "  ")
			_ = enc.Encode(v)
		}
		return
	}
	j.emit(e)
}

func jsonDoc(doc any) any {
	switch d := doc.(type) {
	case *app.StatusReport:
		return jsonStatus{jsonPlan: planJSON(d.PlanReport), Release: d.Release, ReleaseRecord: d.ReleaseRecord, Tasks: d.Tasks}
	case *app.RunReport:
		return runJSON(d)
	case *app.VerifyReport:
		return verifyJSON(d)
	case *app.DoctorReport:
		return doctorJSON(d)
	case *app.PullReport:
		return pullJSON(d)
	case *app.GetReport:
		return getJSON(d)
	case *app.BackupList:
		all := d.Backups
		if all == nil {
			all = []*deploy.Manifest{}
		}
		return map[string]any{"schema": Schema, "command": "rollback", "backups": all}
	case *app.SnapshotList:
		out := []jsonSnapshot{}
		for _, m := range d.Snapshots {
			out = append(out, snapshotJSON(d.Store, m))
		}
		return map[string]any{"schema": Schema, "command": "backup", "snapshots": out}
	case *app.SnapshotReport:
		v := map[string]any{"schema": Schema, "command": "backup", "target": targetJSON(d.Target), "result": d.Result, "exit_code": d.ExitCode}
		if d.Snapshot != nil {
			v["snapshot"] = snapshotJSON(d.Store, d.Snapshot)
		}
		if d.Error != "" {
			v["error"] = d.Error
		}
		return v
	case *app.PruneReport:
		return map[string]any{"schema": Schema, "command": "backup", "target": d.Target, "removed": d.Removed}
	}
	return nil
}

type jsonTarget struct {
	Name       string `json:"name"`
	Env        string `json:"env"`
	Protocol   string `json:"protocol"`
	Host       string `json:"host"`
	Port       int    `json:"port"`
	User       string `json:"user"`
	RemoteRoot string `json:"remote_root"`
}

func targetJSON(t *config.Target) jsonTarget {
	if t == nil {
		return jsonTarget{}
	}
	env := t.Env
	if env == "" {
		env = config.EnvLive
	}
	return jsonTarget{Name: t.Name, Env: env, Protocol: t.Protocol, Host: t.Host, Port: t.EffectivePort(), User: t.User, RemoteRoot: t.RemoteRoot}
}

type jsonBase struct {
	Mode    string `json:"mode"` // marker, ref, date, merge-base, paths, all
	Ref     string `json:"ref,omitempty"`
	Commit  string `json:"commit,omitempty"`
	Head    string `json:"head,omitempty"`
	Commits int    `json:"commits"`
	Exact   bool   `json:"exact"`
}

func baseJSON(b *app.Base) *jsonBase {
	if b == nil {
		return nil
	}
	return &jsonBase{Mode: b.Mode, Ref: b.Ref, Commit: b.Commit, Head: b.Head, Commits: b.Commits, Exact: b.Exact}
}

type jsonFile struct {
	Path    string `json:"path"`
	Kind    string `json:"kind"` // A, M, R, D
	OldPath string `json:"old_path,omitempty"`
	Size    int64  `json:"size"`
	Include bool   `json:"include,omitempty"` // deployed through an include pattern
	// CaseOf marks a delete that goes with a case-only rename: the new path.
	CaseOf string `json:"case_of,omitempty"`
	// Risky is the pattern that makes an upload risky (ADR 033).
	Risky string `json:"risky,omitempty"`
	// Overlay marks a file the marker records as uploaded uncommitted (ADR 036).
	Overlay bool `json:"overlay,omitempty"`
	// Pulled marks an upload the pulled record added (ADR 045).
	Pulled bool `json:"pulled,omitempty"`
	// Ignored marks an ignored copy (hoist clean --ignored, ADR 055), Gone
	// one that the current commit no longer has.
	Ignored bool `json:"ignored,omitempty"`
	Gone    bool `json:"gone,omitempty"`
}

// jsonIncludeCheck says how a range push compared include files (ADR 029).
type jsonIncludeCheck struct {
	Mode      string   `json:"mode"` // manifest, compare, off
	Unchanged int      `json:"unchanged"`
	Listed    int      `json:"folders_listed"`
	Tampered  []string `json:"tampered"`
	Ignored   string   `json:"manifest_error,omitempty"`
}

type jsonSkip struct {
	Path   string `json:"path"`
	Reason string `json:"reason"`
}

// jsonPlan is shared by status, push and rollback.
type jsonPlan struct {
	Schema        int          `json:"schema"`
	Command       string       `json:"command"`
	Target        jsonTarget   `json:"target"`
	Base          *jsonBase    `json:"base,omitempty"`
	MarkerChecked bool         `json:"marker_checked"`
	Marker        *meta.Marker `json:"marker"`
	Uploads       []jsonFile   `json:"uploads"`
	Deletes       []jsonFile   `json:"deletes"`
	Skipped       []jsonSkip   `json:"skipped"`
	// Includes are include-pattern files a range push uploads (--with-includes).
	Includes []jsonFile `json:"includes"`
	// IncludeChanges counts include files whose size differs from the server.
	IncludeChanges int `json:"include_changes,omitempty"`
	// IncludeCheck says how include files were compared; absent when they were not.
	IncludeCheck *jsonIncludeCheck `json:"include_check,omitempty"`
	// Lock is the deploy lock another run holds (status, and runs that were locked out).
	Lock *jsonLock `json:"lock,omitempty"`
	// CaseClashes name paths the server would end up with that differ only in case.
	CaseClashes []string `json:"case_clashes,omitempty"`
	// Overlay are uploads (from git) and deletes (not in git) of paths the
	// marker records as uploaded uncommitted (ADR 036).
	Overlay []jsonFile `json:"overlay"`
	// Conflicts are planned uploads with unresolved conflict markers (ADR 058).
	Conflicts []jsonConflict `json:"conflicts,omitempty"`
}

type jsonConflict struct {
	Path string `json:"path"`
	Line int    `json:"line"` // of the first conflict block
}

// jsonStatus is hoist status: the plan, and on release targets the live release.
type jsonStatus struct {
	jsonPlan
	Release       string              `json:"release,omitempty"`
	ReleaseRecord *meta.ReleaseRecord `json:"release_record,omitempty"`
	// Tasks are the configured tasks per hook.
	Tasks map[string][]string `json:"tasks,omitempty"`
}

// jsonLock is a deploy lock without its token.
type jsonLock struct {
	Owner      meta.LockOwner `json:"owner"`
	Operation  string         `json:"operation"`
	Target     string         `json:"target,omitempty"`
	AcquiredAt time.Time      `json:"acquired_at"`
	ExpiresAt  time.Time      `json:"expires_at"`
}

func planJSON(p app.PlanReport) jsonPlan {
	out := jsonPlan{Schema: Schema, Command: p.Command, Target: targetJSON(p.Target), Base: baseJSON(p.Base), MarkerChecked: p.MarkerChecked, Marker: p.Marker,
		Uploads: filesJSON(p.Uploads), Deletes: filesJSON(p.Deletes), Skipped: []jsonSkip{}, Includes: filesJSON(p.Includes), IncludeChanges: p.IncludeChanges,
		CaseClashes: p.CaseClashes, Overlay: filesJSON(p.Overlay)}
	for _, s := range p.Skipped {
		out.Skipped = append(out.Skipped, jsonSkip{s.Path, s.Reason})
	}
	for _, c := range p.Conflicts {
		out.Conflicts = append(out.Conflicts, jsonConflict(c))
	}
	if l := p.Lock; l != nil {
		out.Lock = &jsonLock{Owner: l.Owner, Operation: l.Operation, Target: l.Target, AcquiredAt: l.AcquiredAt, ExpiresAt: l.ExpiresAt}
	}
	if ic := p.IncludeCheck; ic != nil {
		out.IncludeCheck = &jsonIncludeCheck{Mode: ic.Mode, Unchanged: ic.Unchanged, Listed: ic.Listed, Tampered: orEmpty(ic.Tampered), Ignored: ic.Damaged}
	}
	return out
}

func filesJSON(items []deploy.Item) []jsonFile {
	out := []jsonFile{}
	for _, it := range items {
		f := jsonFile{Path: it.Rel, Kind: it.Kind.String(), Size: it.Size, Include: it.Include, CaseOf: it.CaseOf, Risky: it.Risky, Overlay: it.Overlay, Pulled: it.Pulled, Ignored: it.Ignored, Gone: it.Gone}
		if it.Kind == gitdiff.Renamed {
			f.OldPath = it.OldRel
		}
		out = append(out, f)
	}
	return out
}

// jsonRun extends the plan with what push or rollback did.
type jsonRun struct {
	jsonPlan
	Result     string        `json:"result"`
	ExitCode   int           `json:"exit_code"`
	Backup     string        `json:"backup,omitempty"`
	RollsBack  string        `json:"rolls_back,omitempty"`
	Snapshot   string        `json:"snapshot,omitempty"` // hoist restore
	MarkerSet  bool          `json:"marker_written"`
	Drift      []jsonDrift   `json:"drift"`
	Identical  []string      `json:"identical"` // already on the server, not uploaded
	Files      []jsonOutcome `json:"files"`
	Leftovers  []string      `json:"leftovers"`
	Cleaned    []string      `json:"cleaned"`
	Error      string        `json:"error,omitempty"`
	RestoreErr []string      `json:"restore_errors,omitempty"`
	Warnings   []string      `json:"warnings"`
	Written    *meta.Marker  `json:"written_marker,omitempty"`
	IncludesW  bool          `json:"includes_written,omitempty"` // the run wrote the include manifest
	Plan       *jsonPlanRef  `json:"plan,omitempty"`             // --plan: the saved plan
	PlanID     string        `json:"plan_id,omitempty"`          // --apply: the plan that ran
	Commit     string        `json:"commit,omitempty"`           // hoist mark: the commit recorded
	Verify     *jsonVerify   `json:"verify,omitempty"`           // hoist mark: the comparison before writing
	// RiskyLeftOut are risky uploads left out on LIVE (ADR 033).
	RiskyLeftOut []string `json:"risky_left_out,omitempty"`
	// RemovedDirs are empty folders the run removed after include deletes.
	RemovedDirs []string `json:"removed_dirs,omitempty"`
	// Release targets (ADR 039): the release live after and before the run,
	// the tasks that ran (output redacted) and the old releases removed.
	Release         string        `json:"release,omitempty"`
	PreviousRelease string        `json:"previous_release,omitempty"`
	Tasks           []task.Result `json:"tasks,omitempty"`
	Pruned          []string      `json:"pruned,omitempty"`
	Steps           []jsonStep    `json:"steps,omitempty"`
	// MassDelete: the run deletes more than the target's limit (ADR 047).
	MassDelete *jsonMassDelete `json:"mass_delete,omitempty"`
	// LineEndings are the planned paths whose server copy differs from what
	// was expected only in line endings, which is not drift (ADR 054).
	LineEndings []string `json:"line_endings,omitempty"`
}

type jsonMassDelete struct {
	Count   int    `json:"count"`
	Total   int    `json:"total,omitempty"`
	Percent int    `json:"percent,omitempty"`
	Folders string `json:"folders"`
	Allowed bool   `json:"allowed"`
}

// jsonPlanRef is the plan block of --plan and --apply output.
type jsonPlanRef struct {
	ID        string    `json:"id"`
	ExpiresAt time.Time `json:"expires_at"`
	Path      string    `json:"path"`
}

type jsonDrift struct {
	Path   string `json:"path"`
	Reason string `json:"reason"`
}

type jsonOutcome struct {
	Path    string `json:"path"`
	Op      string `json:"op"`     // upload, delete
	Status  string `json:"status"` // done, failed, skipped, rolled-back
	Error   string `json:"error,omitempty"`
	Include bool   `json:"include,omitempty"` // deployed through an include pattern
}

func runJSON(r *app.RunReport) jsonRun {
	out := jsonRun{jsonPlan: planJSON(r.PlanReport), Result: r.Result, ExitCode: r.ExitCode, Backup: r.Backup, RollsBack: r.RollsBack,
		Snapshot: r.Snapshot, MarkerSet: r.MarkerWritten, Drift: []jsonDrift{}, Identical: orEmpty(r.Identical), Files: outcomeJSON(r.Files),
		Leftovers: orEmpty(r.Leftovers), Cleaned: orEmpty(r.Cleaned), Error: r.Error, RestoreErr: r.RestoreErrors, Warnings: orEmpty(r.Warnings),
		Written: r.Written, PlanID: r.PlanID, Commit: r.Commit, IncludesW: r.IncludesWritten, RiskyLeftOut: r.RiskyLeftOut,
		RemovedDirs: r.RemovedDirs, Release: r.Release, PreviousRelease: r.PreviousRelease, Tasks: r.Tasks, Pruned: r.Pruned, LineEndings: r.LineEndings}
	for _, s := range r.Steps {
		out.Steps = append(out.Steps, jsonStep{Step: s.Stage.String(), Release: s.Detail, Items: s.Items, Files: s.Files, Bytes: s.Bytes,
			Kept: s.Kept, TookMS: s.Took.Milliseconds()})
	}
	for _, d := range r.Drift {
		out.Drift = append(out.Drift, jsonDrift{d.Path, d.Reason})
	}
	if s := r.Saved; s != nil {
		out.Plan = &jsonPlanRef{ID: s.ID, ExpiresAt: s.ExpiresAt, Path: s.Path}
	}
	if r.Verify != nil {
		v := verifyJSON(r.Verify)
		out.Verify = &v
	}
	if m := r.MassDelete; m != nil {
		out.MassDelete = &jsonMassDelete{Count: m.Count, Total: m.Total, Percent: m.Percent, Folders: m.Folders, Allowed: m.Allowed}
	}
	return out
}

// jsonStep is a finished step of a release run: release (the upload),
// shared, switch or prune.
type jsonStep struct {
	Step    string   `json:"step"`
	Release string   `json:"release,omitempty"`
	Items   []string `json:"items,omitempty"`
	Files   int      `json:"files,omitempty"`
	Bytes   int64    `json:"bytes,omitempty"`
	Kept    int      `json:"kept,omitempty"`
	TookMS  int64    `json:"took_ms"`
}

func outcomeJSON(rs []deploy.Result) []jsonOutcome {
	out := []jsonOutcome{}
	for _, r := range rs {
		o := jsonOutcome{Path: r.Item.Rel, Op: "upload", Status: statusWord(r.Status), Include: r.Item.Include}
		if r.Item.Op == deploy.Delete {
			o.Op = "delete"
		}
		if r.Err != nil {
			o.Error = r.Err.Error()
		}
		out = append(out, o)
	}
	return out
}

func statusWord(s deploy.Status) string {
	switch s {
	case deploy.Done:
		return "done"
	case deploy.Failed:
		return "failed"
	case deploy.RolledBack:
		return "rolled-back"
	default:
		return "skipped"
	}
}

type jsonVerify struct {
	Schema    int            `json:"schema"`
	Command   string         `json:"command"`
	Target    jsonTarget     `json:"target"`
	Ref       string         `json:"ref"`
	Commit    string         `json:"commit,omitempty"`
	Scope     string         `json:"scope"` // all, range, paths
	Base      *jsonBase      `json:"base,omitempty"`
	Fast      bool           `json:"fast"`
	Checked   int            `json:"checked"`
	Result    string         `json:"result"` // match, mismatch, error
	ExitCode  int            `json:"exit_code"`
	Problems  []deploy.Check `json:"problems"`
	Extra     []deploy.Check `json:"extra"`
	ExtraDone bool           `json:"extra_checked"`
	// Overlay are files holding what the marker records as uploaded uncommitted.
	Overlay []deploy.Check `json:"overlay"`
	// LineEndings are files that differ only in line endings; they count as matching (ADR 054).
	LineEndings []deploy.Check `json:"line_endings"`
	// Ignored are files from git that the target ignores and the server still
	// has (--extra); they do not change the result (ADR 055).
	Ignored []deploy.Check `json:"ignored"`
	Error   string         `json:"error,omitempty"`
}

func verifyJSON(v *app.VerifyReport) jsonVerify {
	out := jsonVerify{Schema: Schema, Command: "verify", Target: targetJSON(v.Target), Ref: v.Ref, Commit: v.Commit, Scope: v.Scope, Base: baseJSON(v.Base),
		Fast: v.Fast, Checked: v.Checked, Result: v.Result, ExitCode: v.ExitCode, Problems: v.Problems, Extra: v.Extra, ExtraDone: v.ExtraDone, Error: v.Error, Overlay: v.Overlay, LineEndings: v.LineEndings, Ignored: v.Ignored}
	if out.Ignored == nil {
		out.Ignored = []deploy.Check{}
	}
	if out.LineEndings == nil {
		out.LineEndings = []deploy.Check{}
	}
	if out.Overlay == nil {
		out.Overlay = []deploy.Check{}
	}
	if out.Problems == nil {
		out.Problems = []deploy.Check{}
	}
	if out.Extra == nil {
		out.Extra = []deploy.Check{}
	}
	return out
}

type jsonPull struct {
	Schema   int            `json:"schema"`
	Command  string         `json:"command"`
	Target   jsonTarget     `json:"target"`
	Base     string         `json:"base,omitempty"` // the deployed commit merged against
	Result   string         `json:"result"`         // pulled, conflict, nothing, error
	ExitCode int            `json:"exit_code"`
	Files    []jsonPullFile `json:"files"`
	// LineEndings are files whose server copy differs from the base only in line endings (ADR 054).
	LineEndings []string `json:"line_endings,omitempty"`
	Backup      string   `json:"backup,omitempty"` // folder of the previous local files
	Error       string   `json:"error,omitempty"`
}

type jsonPullFile struct {
	Path      string `json:"path"`
	Status    string `json:"status"` // merged, conflict, unmergeable, theirs, ours, added, same, pulled, unchanged, missing
	Conflicts int    `json:"conflicts,omitempty"`
	Reason    string `json:"reason,omitempty"`
	Server    string `json:"server_sha256,omitempty"`
	Backup    string `json:"backup,omitempty"`
	// LineEndings: the server copy of a same or unchanged file has other line endings.
	LineEndings bool `json:"line_endings,omitempty"`
	// Line is where the conflict markers in the file start.
	Line int `json:"line,omitempty"`
	// Edited: the replaced file had been edited after the conflict; backup has that version.
	Edited bool `json:"edited,omitempty"`
}

func pullJSON(p *app.PullReport) jsonPull {
	out := jsonPull{Schema: Schema, Command: "pull", Target: targetJSON(p.Target), Base: p.Base, Result: p.Result, ExitCode: p.ExitCode,
		Files: []jsonPullFile{}, LineEndings: p.LineEndings, Backup: p.Backup, Error: p.Error}
	for _, f := range p.Files {
		out.Files = append(out.Files, jsonPullFile{Path: f.Path, Status: f.Status, Conflicts: f.Conflicts, Reason: f.Reason, Server: f.Server, Backup: f.Backup, LineEndings: f.LineEndings, Line: f.Line, Edited: f.Edited})
	}
	return out
}

type jsonGet struct {
	Schema   int           `json:"schema"`
	Command  string        `json:"command"`
	Target   jsonTarget    `json:"target"`
	Result   string        `json:"result"` // downloaded, nothing, error
	ExitCode int           `json:"exit_code"`
	Files    []jsonGetFile `json:"files"`
	Skipped  []jsonGetSkip `json:"skipped"`
	Ignored  int           `json:"ignored"`
	Backup   string        `json:"backup,omitempty"` // folder of the previous local files
	Error    string        `json:"error,omitempty"`
}

type jsonGetFile struct {
	Path     string `json:"path"`
	Remote   string `json:"remote"`
	Size     int64  `json:"size"`
	SHA256   string `json:"sha256"`
	Status   string `json:"status"` // created, overwritten, same, pending
	Unsaved  bool   `json:"unsaved,omitempty"`
	Backup   string `json:"backup,omitempty"`
	Recorded bool   `json:"recorded,omitempty"`
	// LineEndings: the local file differed only in line endings (ADR 054).
	LineEndings bool `json:"line_endings,omitempty"`
}

type jsonGetSkip struct {
	Path   string `json:"path"`
	Reason string `json:"reason"`
}

func getJSON(g *app.GetReport) jsonGet {
	out := jsonGet{Schema: Schema, Command: "get", Target: targetJSON(g.Target), Result: g.Result, ExitCode: g.ExitCode,
		Files: []jsonGetFile{}, Skipped: []jsonGetSkip{}, Ignored: g.Ignored, Backup: g.Backup, Error: g.Error}
	for _, f := range g.Files {
		out.Files = append(out.Files, jsonGetFile{f.Path, f.Remote, f.Size, f.SHA256, f.Status, f.Unsaved, f.Backup, f.Recorded, f.LineEndings})
	}
	for _, s := range g.Skipped {
		out.Skipped = append(out.Skipped, jsonGetSkip{s.Path, s.Reason})
	}
	return out
}

type jsonSnapshot struct {
	ID         string    `json:"id"`
	Target     string    `json:"target"`
	RemoteRoot string    `json:"remote_root"`
	CreatedAt  time.Time `json:"created_at"`
	Complete   bool      `json:"complete"`
	Archive    bool      `json:"archive"`
	Path       string    `json:"path"`
	Files      int       `json:"files"`
	Linked     int       `json:"linked"`
	Bytes      int64     `json:"bytes"`
	Paths      []string  `json:"paths"`
	Excludes   []string  `json:"excludes"`
	Base       string    `json:"base,omitempty"`
	Marker     any       `json:"marker"`
	Errors     []string  `json:"errors"`
	Skipped    []string  `json:"skipped_symlinks"`
	// Release is the live release of a release target at snapshot time.
	Release string `json:"release,omitempty"`
}

func snapshotJSON(s snapshot.Store, m *snapshot.Manifest) jsonSnapshot {
	j := jsonSnapshot{ID: m.ID, Target: m.Target, RemoteRoot: m.RemoteRoot, CreatedAt: m.CreatedAt, Complete: m.Complete, Archive: m.Archive,
		Path: s.Path(m.ID), Files: len(m.Files), Bytes: m.Bytes(), Paths: orEmpty(m.Paths), Excludes: orEmpty(m.Excludes), Base: m.Base,
		Errors: orEmpty(m.Errors), Skipped: orEmpty(m.Skipped), Release: m.Release}
	if m.Archive {
		j.Path = s.ArchivePath(m.ID)
	}
	for _, f := range m.Files {
		if f.Linked {
			j.Linked++
		}
	}
	if mk, err := meta.ParseMarker(m.Marker); err == nil {
		j.Marker = mk
	}
	return j
}

func orEmpty(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

// porcelain prints hoist status as KIND<TAB>PATH lines.
type porcelain struct{ quiet }

func (p *porcelain) Emit(e app.Event) {
	r, ok := e.(app.Report)
	if !ok {
		p.emit(e)
		return
	}
	s, ok := r.Doc.(*app.StatusReport)
	if !ok {
		return
	}
	for _, it := range s.Uploads {
		if it.Kind == gitdiff.Renamed && it.OldRel != "" {
			io.WriteString(p.out, "R\t"+it.OldRel+"\t"+it.Rel+"\n")
			continue
		}
		io.WriteString(p.out, it.Kind.String()+"\t"+it.Rel+"\n")
	}
	for _, it := range s.Deletes {
		io.WriteString(p.out, "D\t"+it.Rel+"\n")
	}
	for _, sk := range s.Skipped {
		io.WriteString(p.out, "!\t"+sk.Path+"\t"+sk.Reason+"\n")
	}
}

type jsonDoctorCheck struct {
	Path   string `json:"path"`
	URL    string `json:"url"`
	Status int    `json:"status"`
	Result string `json:"result"` // protected, exposed, unclear
	Note   string `json:"note,omitempty"`
}

func doctorJSON(d *app.DoctorReport) map[string]any {
	checks := []jsonDoctorCheck{}
	for _, c := range d.Checks {
		checks = append(checks, jsonDoctorCheck{c.Path, c.URL, c.Status, c.Result, c.Note})
	}
	v := map[string]any{"schema": Schema, "command": "doctor", "target": targetJSON(d.Target), "url": d.URL,
		"result": d.Result, "exit_code": d.ExitCode, "checks": checks, "unchecked": d.Unchecked}
	if d.Error != "" {
		v["error"] = d.Error
	}
	if len(d.VSCodeIgnored) > 0 {
		var ign []map[string]string
		for _, f := range d.VSCodeIgnored {
			ign = append(ign, map[string]string{"field": f, "reason": config.VSCodeReplaced(f)})
		}
		v["vscode_ignored"] = ign
	}
	return v
}
