package cmd

import (
	"encoding/json"
	"fmt"
	"io"

	"github.com/rasalas/hoist/internal/config"
	"github.com/rasalas/hoist/internal/deploy"
	"github.com/rasalas/hoist/internal/gitdiff"
	"github.com/rasalas/hoist/internal/meta"
	"github.com/rasalas/hoist/internal/term"
)

// jsonSchema versions the --json output. Fields are only ever added.
const jsonSchema = 1

// jsonW receives the JSON document while human output moves to stderr.
var jsonW io.Writer

// startJSON routes line output to stderr and disables prompts and the TUI.
func startJSON() {
	jsonW = term.W
	term.W = term.E
	ui.interactive, ui.stdinTTY = false, false
}

func emitJSON(v any) {
	enc := json.NewEncoder(jsonW)
	enc.SetIndent("", "  ")
	_ = enc.Encode(v)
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

type jsonFile struct {
	Path    string `json:"path"`
	Kind    string `json:"kind"` // A, M, R, D
	OldPath string `json:"old_path,omitempty"`
	Size    int64  `json:"size"`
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
}

func planJSON(command string, pl *planned) jsonPlan {
	out := jsonPlan{Schema: jsonSchema, Command: command, Target: targetJSON(pl.sess.target), MarkerChecked: pl.markerRead, Marker: pl.marker,
		Uploads: []jsonFile{}, Deletes: []jsonFile{}, Skipped: []jsonSkip{}, IncludeChanges: pl.includeChanges}
	out.Base = &jsonBase{Mode: pl.mode}
	out.Includes = filesJSON(pl.includes)
	if r := pl.rng; r != nil {
		out.Base.Ref, out.Base.Commit, out.Base.Head, out.Base.Commits, out.Base.Exact = r.BaseRef, r.Base, r.Head, r.Commits, r.Exact
	}
	out.Uploads = filesJSON(pl.plan.Uploads)
	out.Deletes = filesJSON(pl.plan.Deletes)
	for _, s := range pl.plan.Skipped {
		out.Skipped = append(out.Skipped, jsonSkip{s.Path, s.Reason})
	}
	return out
}

func filesJSON(items []deploy.Item) []jsonFile {
	out := []jsonFile{}
	for _, it := range items {
		f := jsonFile{Path: it.Rel, Kind: it.Kind.String(), Size: it.Size}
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
	Result     string        `json:"result"` // see runResult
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
	Plan       *jsonPlanRef  `json:"plan,omitempty"`    // --plan: the saved plan
	PlanID     string        `json:"plan_id,omitempty"` // --apply: the plan that ran
	Commit     string        `json:"commit,omitempty"`  // hoist mark: the commit recorded
	Verify     *jsonVerify   `json:"verify,omitempty"`  // hoist mark: the comparison before writing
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

func sprintErrs(errs []error) []string {
	var out []string
	for _, e := range errs {
		out = append(out, fmt.Sprint(e))
	}
	return out
}
