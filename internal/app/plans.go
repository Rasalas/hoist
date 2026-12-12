package app

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/rasalas/hoist/internal/config"
	"github.com/rasalas/hoist/internal/deploy"
	"github.com/rasalas/hoist/internal/private"
)

// PlanTTL is how long a saved plan can be applied.
const PlanTTL = 24 * time.Hour

// SavedPlan is what --plan stores and --apply runs: the selection, the local
// content and the server state it was checked against (ADR 019).
type SavedPlan struct {
	Schema    int        `json:"schema"`
	ID        string     `json:"id"`
	Command   string     `json:"command"`
	CreatedAt time.Time  `json:"created_at"`
	ExpiresAt time.Time  `json:"expires_at"`
	Target    PlanTarget `json:"target"`
	// Options are the flags that shape the plan, restored by --apply.
	Options   PlanOptions       `json:"options"`
	Base      string            `json:"base,omitempty"`
	Head      string            `json:"head,omitempty"`
	Uploads   []deploy.PlanItem `json:"uploads"`
	Deletes   []deploy.PlanItem `json:"deletes"`
	Identical []deploy.PlanItem `json:"identical"`
	Armed     bool              `json:"armed"`
	Marker    string            `json:"marker"`             // sha256 of the deploy marker, "" when there is none
	Includes  string            `json:"includes,omitempty"` // sha256 of the include manifest, "" when there is none
	RollsBack string            `json:"rolls_back,omitempty"`
	Snapshot  string            `json:"snapshot,omitempty"`
	Commit    string            `json:"commit,omitempty"` // hoist mark
	// Release targets (ADR 039): the strategy, a digest of the release
	// settings and tasks, the release current pointed at, and the release a
	// rollback switches to.
	Strategy       string `json:"strategy,omitempty"`
	ConfigDigest   string `json:"config_digest,omitempty"`
	CurrentRelease string `json:"current_release,omitempty"`
	Release        string `json:"release,omitempty"`
	Docroot        string `json:"docroot,omitempty"` // what hoist docroot found at the docroot

	Path string `json:"-"` // the file it was saved to or loaded from
}

// PlanTarget is the server a plan was made for.
type PlanTarget struct {
	Name       string `json:"name"`
	Protocol   string `json:"protocol"`
	Host       string `json:"host"`
	Port       int    `json:"port"`
	User       string `json:"user"`
	RemoteRoot string `json:"remote_root"`
}

// PlanTargetOf describes t as plans record it.
func PlanTargetOf(t *config.Target) PlanTarget {
	return PlanTarget{Name: t.Name, Protocol: t.Protocol, Host: t.Host, Port: t.EffectivePort(), User: t.User, RemoteRoot: t.RemoteRoot}
}

// PlanOptions are the flags that shape a plan.
type PlanOptions struct {
	Paths        []string `json:"paths,omitempty"`
	Since        string   `json:"since,omitempty"`
	SinceDate    string   `json:"since_date,omitempty"`
	Uncommitted  bool     `json:"uncommitted,omitempty"`
	All          bool     `json:"all,omitempty"`
	WithIncludes bool     `json:"with_includes,omitempty"` // read from old plans; ignored
	NoIncludes   bool     `json:"no_includes,omitempty"`
	Fast         bool     `json:"fast,omitempty"`
	Force        bool     `json:"force,omitempty"`
	Clean        bool     `json:"clean,omitempty"`
	AllowRisky   bool     `json:"allow_risky,omitempty"`
	// AllowMassDelete: --allow-mass-delete (ADR 047).
	AllowMassDelete bool `json:"allow_mass_delete,omitempty"`
	// AllowConflicts: --allow-conflict-markers (ADR 058).
	AllowConflicts bool     `json:"allow_conflict_markers,omitempty"`
	Excludes       []string `json:"excludes,omitempty"` // hoist restore
	Prune          bool     `json:"prune,omitempty"`    // hoist clean on a release target
	Task           string   `json:"task,omitempty"`     // hoist task run
	Ignored        bool     `json:"ignored,omitempty"`  // hoist clean --ignored
}

// PlanError is a plan that cannot be applied: unknown, expired, damaged,
// made by another command or for another target (exit 2).
type PlanError struct{ Msg string }

func (e *PlanError) Error() string { return e.Msg }

func planErr(f string, a ...any) error { return &PlanError{Msg: fmt.Sprintf(f, a...)} }

// Gate is what the gate re-validates at --apply.
func (p *SavedPlan) Gate() *deploy.SavedPlan {
	return &deploy.SavedPlan{ID: p.ID, Uploads: p.Uploads, Deletes: p.Deletes, Identical: p.Identical, Armed: p.Armed, Marker: p.Marker, Includes: p.Includes,
		CurrentRelease: p.CurrentRelease, Docroot: p.Docroot, AllowMassDelete: p.Options.AllowMassDelete}
}

// CheckTarget refuses a plan made for another target or server.
func (p *SavedPlan) CheckTarget(t *config.Target) error {
	if cur := PlanTargetOf(t); cur != p.Target {
		return planErr("plan %s was made for target %s (%s), but the config now gives %s (%s); run --plan again",
			p.ID, p.Target.Name, p.Target.Host+p.Target.RemoteRoot, cur.Name, cur.Host+cur.RemoteRoot)
	}
	return nil
}

// PlanStore keeps saved plans in a project's .hoist/plans, owner-only.
type PlanStore struct {
	Dir string
	Now func() time.Time
}

// Plans is the store of the project at root.
func (rt *Runtime) Plans(root string) PlanStore {
	return PlanStore{Dir: filepath.Join(root, config.PlansDir), Now: rt.Now}
}

// New records a prepared run for command; armed says whether its deletes take part.
func (s PlanStore) New(command string, t *config.Target, p *deploy.Prepared, armed bool) (*SavedPlan, error) {
	id := make([]byte, 4)
	if _, err := rand.Read(id); err != nil {
		return nil, err
	}
	snap, err := p.Snapshot(armed)
	if err != nil {
		return nil, err
	}
	now := s.Now().UTC().Truncate(time.Second)
	spec := p.Spec()
	return &SavedPlan{Schema: 1, ID: hex.EncodeToString(id), Command: command, CreatedAt: now, ExpiresAt: now.Add(PlanTTL),
		Target: PlanTargetOf(t), Armed: armed, Marker: snap.Marker, Includes: snap.Includes, RollsBack: spec.RollsBack, Snapshot: spec.Snapshot,
		Uploads: snap.Uploads, Deletes: snap.Deletes, Identical: snap.Identical, CurrentRelease: snap.CurrentRelease, Docroot: snap.Docroot}, nil
}

// Save writes the plan and prunes expired ones.
func (s PlanStore) Save(p *SavedPlan) error {
	if err := private.Root(s.Dir); err != nil {
		return err
	}
	ignore := filepath.Join(s.Dir, ".gitignore")
	if _, err := os.Stat(ignore); errors.Is(err, fs.ErrNotExist) {
		_ = private.WriteFile(ignore, []byte("*\n"))
	}
	s.prune()
	b, err := json.MarshalIndent(p, "", "  ")
	if err != nil {
		return err
	}
	p.Path = filepath.Join(s.Dir, p.ID+".json")
	return private.WriteFile(p.Path, append(b, '\n'))
}

func (s PlanStore) prune() {
	es, _ := os.ReadDir(s.Dir)
	for _, e := range es {
		if !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		path := filepath.Join(s.Dir, e.Name())
		var p SavedPlan
		if b, err := os.ReadFile(path); err == nil && json.Unmarshal(b, &p) == nil && s.Now().After(p.ExpiresAt) {
			_ = os.Remove(path)
		}
	}
}

var planIDPattern = regexp.MustCompile(`^[0-9a-f]{8}$`)

// Load reads plan id for command. Unknown, expired and foreign plans are
// PlanErrors; an expired plan is removed.
func (s PlanStore) Load(id, command string) (*SavedPlan, error) {
	if !planIDPattern.MatchString(id) {
		return nil, planErr("%q is not a plan id (8 hex digits, printed by --plan)", id)
	}
	path := filepath.Join(s.Dir, id+".json")
	b, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, planErr("no saved plan %s in %s (plans expire after 24 hours; run --plan again)", id, config.PlansDir)
	}
	if err != nil {
		return nil, err
	}
	var p SavedPlan
	if err := json.Unmarshal(b, &p); err != nil {
		return nil, planErr("plan %s is damaged: %v", id, err)
	}
	p.Path = path
	switch {
	case s.Now().After(p.ExpiresAt):
		_ = os.Remove(path)
		return nil, planErr("plan %s expired at %s; run --plan again", id, p.ExpiresAt.Local().Format("2006-01-02 15:04"))
	case p.Command != command:
		return nil, planErr("plan %s was made by hoist %s, not hoist %s", id, p.Command, command)
	}
	return &p, nil
}

// Remove deletes an applied plan.
func (s PlanStore) Remove(p *SavedPlan) { _ = os.Remove(p.Path) }
