package cmd

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/rasalas/hoist/internal/config"
	"github.com/rasalas/hoist/internal/deploy"
	"github.com/rasalas/hoist/internal/gitdiff"
	"github.com/rasalas/hoist/internal/term"
	"github.com/rasalas/hoist/internal/ui/view"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

// planTTL is how long a saved plan can be applied.
const planTTL = 24 * time.Hour

// now is swapped in tests.
var now = time.Now

// savedPlan is what --plan stores and --apply runs: the selection, the local
// content and the server state it was checked against (ADR 019).
type savedPlan struct {
	Schema    int        `json:"schema"`
	ID        string     `json:"id"`
	Command   string     `json:"command"`
	CreatedAt time.Time  `json:"created_at"`
	ExpiresAt time.Time  `json:"expires_at"`
	Target    planTarget `json:"target"`
	// Options are the flags that shape the plan, restored by --apply.
	Options   planOptions `json:"options"`
	Base      string      `json:"base,omitempty"`
	Head      string      `json:"head,omitempty"`
	Uploads   []planItem  `json:"uploads"`
	Deletes   []planItem  `json:"deletes"`
	Identical []planItem  `json:"identical"`
	Armed     bool        `json:"armed"`
	Marker    string      `json:"marker"` // sha256 of the deploy marker, "" when there is none
	RollsBack string      `json:"rolls_back,omitempty"`
	Snapshot  string      `json:"snapshot,omitempty"`
	Commit    string      `json:"commit,omitempty"` // hoist mark

	path string
}

type planTarget struct {
	Name       string `json:"name"`
	Protocol   string `json:"protocol"`
	Host       string `json:"host"`
	Port       int    `json:"port"`
	User       string `json:"user"`
	RemoteRoot string `json:"remote_root"`
}

type planOptions struct {
	Paths        []string `json:"paths,omitempty"`
	Since        string   `json:"since,omitempty"`
	SinceDate    string   `json:"since_date,omitempty"`
	Uncommitted  bool     `json:"uncommitted,omitempty"`
	All          bool     `json:"all,omitempty"`
	WithIncludes bool     `json:"with_includes,omitempty"`
	Fast         bool     `json:"fast,omitempty"`
	Force        bool     `json:"force,omitempty"`
	Clean        bool     `json:"clean,omitempty"`
	Excludes     []string `json:"excludes,omitempty"` // hoist restore
}

type planItem struct {
	Path   string    `json:"path"`
	Remote string    `json:"remote"`
	Local  string    `json:"local_sha256,omitempty"`
	Server planState `json:"server"`
}

type planState struct {
	Exists bool   `json:"exists"`
	Size   int64  `json:"size,omitempty"`
	Sum    string `json:"sha256,omitempty"`
}

// jsonPlanRef is the plan block of --plan and --apply JSON output.
type jsonPlanRef struct {
	ID        string    `json:"id"`
	ExpiresAt time.Time `json:"expires_at"`
	Path      string    `json:"path"`
}

func addPlanApplyFlags(c *cobra.Command, plan *bool, apply *string) {
	f := c.Flags()
	f.BoolVar(plan, "plan", false, "check the server, print the plan and save it with a plan id; change nothing")
	f.StringVar(apply, "apply", "", "run the saved plan with this id; refuses if anything changed since")
}

func plansDir(root string) string { return filepath.Join(root, config.PlansDir) }

func planTargetOf(t *config.Target) planTarget {
	return planTarget{Name: t.Name, Protocol: t.Protocol, Host: t.Host, Port: t.EffectivePort(), User: t.User, RemoteRoot: t.RemoteRoot}
}

func stateOf(st deploy.State) planState {
	if !st.Exists {
		return planState{}
	}
	return planState{Exists: true, Size: st.Size, Sum: hex.EncodeToString(st.Sum[:])}
}

func fileSum(p string) (string, error) {
	b, err := os.ReadFile(p)
	if err != nil {
		return "", err
	}
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:]), nil
}

func markerSum(raw []byte) string {
	if raw == nil {
		return ""
	}
	s := sha256.Sum256(raw)
	return hex.EncodeToString(s[:])
}

// items records the items of a section with their local and server state.
func (o *op) planItems(items []deploy.Item) ([]planItem, error) {
	out := []planItem{}
	for _, it := range items {
		pi := planItem{Path: it.Rel, Remote: it.Remote}
		if it.Op == deploy.Upload {
			sum, err := fileSum(it.Local)
			if err != nil {
				return nil, err
			}
			pi.Local = sum
		}
		pi.Server = stateOf(o.state(it))
		out = append(out, pi)
	}
	return out, nil
}

// newSavedPlan captures an inspected op.
func newSavedPlan(command string, f *flow) (*savedPlan, error) {
	o := f.o
	id := make([]byte, 4)
	if _, err := rand.Read(id); err != nil {
		return nil, err
	}
	t := now().UTC().Truncate(time.Second)
	sp := &savedPlan{Schema: 1, ID: hex.EncodeToString(id), Command: command, CreatedAt: t, ExpiresAt: t.Add(planTTL),
		Target: planTargetOf(o.sess.target), Armed: f.armed, Marker: markerSum(o.prevMarker), RollsBack: o.rollsBack, Snapshot: o.snapshot}
	var err error
	if sp.Uploads, err = o.planItems(o.uploads); err != nil {
		return nil, err
	}
	if sp.Deletes, err = o.planItems(o.deletes); err != nil {
		return nil, err
	}
	if sp.Identical, err = o.planItems(o.identical); err != nil {
		return nil, err
	}
	return sp, nil
}

// save writes the plan owner-only below .hoist/plans and prunes expired ones.
func (sp *savedPlan) save(root string) error {
	dir := plansDir(root)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	_ = os.Chmod(dir, 0o700)
	ignore := filepath.Join(dir, ".gitignore")
	if _, err := os.Stat(ignore); errors.Is(err, fs.ErrNotExist) {
		_ = os.WriteFile(ignore, []byte("*\n"), 0o600)
	}
	prunePlans(dir)
	b, err := json.MarshalIndent(sp, "", "  ")
	if err != nil {
		return err
	}
	sp.path = filepath.Join(dir, sp.ID+".json")
	return os.WriteFile(sp.path, append(b, '\n'), 0o600)
}

func prunePlans(dir string) {
	es, _ := os.ReadDir(dir)
	for _, e := range es {
		if !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		p := filepath.Join(dir, e.Name())
		var sp savedPlan
		if b, err := os.ReadFile(p); err == nil && json.Unmarshal(b, &sp) == nil && now().After(sp.ExpiresAt) {
			_ = os.Remove(p)
		}
	}
}

var planIDPattern = regexp.MustCompile(`^[0-9a-f]{8}$`)

// loadPlan reads a plan for command; unknown, expired and foreign plans are usage errors.
func loadPlan(root, id, command string) (*savedPlan, error) {
	if !planIDPattern.MatchString(id) {
		return nil, usagef("%q is not a plan id (8 hex digits, printed by --plan)", id)
	}
	p := filepath.Join(plansDir(root), id+".json")
	b, err := os.ReadFile(p)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, usagef("no saved plan %s in %s (plans expire after 24 hours; run --plan again)", id, config.PlansDir)
	}
	if err != nil {
		return nil, failure(err)
	}
	var sp savedPlan
	if err := json.Unmarshal(b, &sp); err != nil {
		return nil, usagef("plan %s is damaged: %v", id, err)
	}
	sp.path = p
	switch {
	case now().After(sp.ExpiresAt):
		_ = os.Remove(p)
		return nil, usagef("plan %s expired at %s; run --plan again", id, sp.ExpiresAt.Local().Format("2006-01-02 15:04"))
	case sp.Command != command:
		return nil, usagef("plan %s was made by hoist %s, not hoist %s", id, sp.Command, command)
	}
	return &sp, nil
}

// checkTarget refuses a plan made for another target or server.
func (sp *savedPlan) checkTarget(t *config.Target) error {
	if cur := planTargetOf(t); cur != sp.Target {
		return usagef("plan %s was made for target %s (%s), but the config now gives %s (%s); run --plan again",
			sp.ID, sp.Target.Name, sp.Target.Host+sp.Target.RemoteRoot, cur.Name, cur.Host+cur.RemoteRoot)
	}
	return nil
}

// stale is a usage error: the local side no longer matches the plan.
func (sp *savedPlan) stale(format string, a ...any) error {
	return usagef("plan %s is out of date: %s; nothing was changed. Run --plan again.", sp.ID, fmt.Sprintf(format, a...))
}

// apply checks the inspected op against the plan and runs it.
func (sp *savedPlan) apply(ctx context.Context, f *flow) error {
	o := f.o
	f.rep.PlanID = sp.ID
	if f.armed != sp.Armed {
		return f.rep.done(sp.stale("deletes were armed differently"))
	}
	ups, err := o.planItems(o.uploads)
	if err != nil {
		return f.rep.done(failure(err))
	}
	dels, err := o.planItems(o.deletes)
	if err != nil {
		return f.rep.done(failure(err))
	}
	same, err := o.planItems(o.identical)
	if err != nil {
		return f.rep.done(failure(err))
	}
	// Which files are candidates depends only on the local side; whether one
	// is identical on the server is covered by the server states below.
	all := append(append(append([]planItem{}, ups...), dels...), same...)
	want := append(append(append([]planItem{}, sp.Uploads...), sp.Deletes...), sp.Identical...)
	if msg := diffItems(want, all, func(p planItem) string { return p.Path + "\x00" + p.Remote }); msg != "" {
		return f.rep.done(sp.stale("the files differ (%s)", msg))
	}
	if msg := diffItems(want, all, func(p planItem) string { return p.Path + "\x00" + p.Local }); msg != "" {
		return f.rep.done(sp.stale("local content changed (%s)", msg))
	}
	if markerSum(o.prevMarker) != sp.Marker {
		return sp.drifted(f, "the deploy marker changed")
	}
	if msg := diffItems(want, all, func(p planItem) string {
		return p.Path + "\x00" + fmt.Sprint(p.Server.Exists, p.Server.Size, p.Server.Sum)
	}); msg != "" {
		return sp.drifted(f, msg)
	}
	sel := func(items []deploy.Item, saved []planItem) []deploy.Item {
		ok := map[string]bool{}
		for _, p := range saved {
			ok[p.Remote] = true
		}
		var out []deploy.Item
		for _, it := range items {
			if ok[it.Remote] {
				out = append(out, it)
			}
		}
		return out
	}
	runUps := sel(o.uploads, sp.Uploads)
	var runDels []deploy.Item
	if sp.Armed {
		runDels = sel(o.deletes, sp.Deletes)
	}
	f.prepare()
	f.scr.print(view.PlanCard(term.T, f.card(), term.Width))
	if err := f.checkDrift(runUps, runDels); err != nil {
		return f.rep.done(err)
	}
	err = f.execute(ctx, runUps, runDels, sp.Options.Clean)
	if o.executed {
		_ = os.Remove(sp.path)
	}
	return err
}

func (sp *savedPlan) drifted(f *flow, msg string) error {
	f.rep.Result = "drift"
	f.scr.message(false, "The server changed since plan "+sp.ID, view.Bad(term.T, msg), view.Muted("nothing was changed; run --plan again to review the new state"))
	return f.rep.done(silentExit(exitDrift))
}

// diffItems compares two item lists by key and names the first differences.
func diffItems(want, got []planItem, key func(planItem) string) string {
	a, b := map[string]string{}, map[string]string{}
	for _, p := range want {
		a[key(p)] = p.Path
	}
	for _, p := range got {
		b[key(p)] = p.Path
	}
	var diff []string
	for k, p := range a {
		if _, ok := b[k]; !ok {
			diff = append(diff, p)
		}
	}
	for k, p := range b {
		if _, ok := a[k]; !ok {
			diff = append(diff, p)
		}
	}
	if len(diff) == 0 {
		return ""
	}
	sort.Strings(diff)
	diff = uniq(diff)
	if len(diff) > 3 {
		return strings.Join(diff[:3], ", ") + fmt.Sprintf(" and %d more", len(diff)-3)
	}
	return strings.Join(diff, ", ")
}

func uniq(s []string) []string {
	var out []string
	for i, v := range s {
		if i == 0 || v != s[i-1] {
			out = append(out, v)
		}
	}
	return out
}

// savePlanFor stores an inspected op as a plan instead of running it.
func savePlanFor(f *flow, command string, pl *planned) error {
	f.prepare()
	f.scr.print(view.PlanCard(term.T, f.card(), term.Width))
	ups, dels := f.selection(nil, nil)
	if err := f.checkDrift(ups, dels); err != nil {
		return f.rep.done(err)
	}
	sp, err := newSavedPlan(command, f)
	if err != nil {
		return f.rep.done(failure(err))
	}
	if command == "restore" {
		sp.Options.Paths, sp.Options.Excludes, sp.Options.Fast = restoreArgs, restoreFlags.excludes, restoreFlags.fast
	}
	if pl != nil {
		sp.Options = currentOptions(pl.paths)
		sp.Base, sp.Head = pl.baseCommit(), pl.head()
		if pl.rng == nil && pl.mode != modeAll {
			sp.Head = ""
		}
	}
	sp.Options.Force, sp.Options.Clean = f.force, f.clean
	if command == "mark" {
		sp.Commit = f.o.commit
	}
	if err := sp.save(f.o.sess.project.Root); err != nil {
		return f.rep.done(failure(fmt.Errorf("save the plan: %w", err)))
	}
	f.o.discard()
	f.rep.Result = "planned"
	f.rep.Plan = &jsonPlanRef{ID: sp.ID, ExpiresAt: sp.ExpiresAt, Path: filepath.ToSlash(filepath.Join(config.PlansDir, sp.ID+".json"))}
	th := term.T
	if !f.scr.quiet {
		f.scr.print(view.Message(th, th.Styles.CardPlan, th.Styles.Title.Render("Plan saved "+th.Glyphs.Sep+" "+sp.ID),
			[]view.Part{view.Text("hoist " + command + " --apply " + sp.ID + targetFlag(f.o.sess)),
				view.Muted("runs exactly this plan until " + sp.ExpiresAt.Local().Format("2006-01-02 15:04") + "; it refuses if the files or the server change")},
			term.Width))
	}
	return f.rep.done(nil)
}

// targetFlag repeats -t when the plan is not for the default target.
func targetFlag(s *session) string {
	if flags.target != "" {
		return " -t " + s.target.Name
	}
	return ""
}

func currentOptions(paths []string) planOptions {
	return planOptions{Paths: paths, Since: planFlags.since, SinceDate: planFlags.sinceDate, Uncommitted: planFlags.uncommitted, All: planFlags.all,
		WithIncludes: pushFlags.withIncludes, Fast: pushFlags.fast}
}

// applyConflicts rejects flags that would change a saved plan.
func applyConflicts(cmd *cobra.Command, args []string, allowed ...string) error {
	ok := map[string]bool{"apply": true, "json": true, "target": true, "config": true, "plain": true, "trust-host-key": true}
	for _, a := range allowed {
		ok[a] = true
	}
	var bad []string
	cmd.Flags().VisitAll(func(f *pflag.Flag) {
		if f.Changed && !ok[f.Name] {
			bad = append(bad, "--"+f.Name)
		}
	})
	if len(args) > 0 {
		bad = append(bad, "paths")
	}
	if len(bad) > 0 {
		return usagef("--apply runs the saved plan as it is; %s cannot change it (run --plan again instead)", strings.Join(bad, ", "))
	}
	return nil
}

// applyPush runs a plan saved by hoist push --plan.
func applyPush(cmd *cobra.Command, args []string) error {
	p, err := loadProject()
	if err != nil {
		return err
	}
	if err := applyConflicts(cmd, args); err != nil {
		return err
	}
	sp, err := loadPlan(p.Root, pushFlags.apply, "push")
	if err != nil {
		return err
	}
	o := sp.Options
	planFlags.since, planFlags.sinceDate, planFlags.uncommitted, planFlags.all = o.Since, o.SinceDate, o.Uncommitted, o.All
	pushFlags.withIncludes, pushFlags.fast, pushFlags.force, pushFlags.clean, pushFlags.delete = o.WithIncludes, o.Fast, o.Force, o.Clean, sp.Armed
	if flags.target == "" {
		flags.target = sp.Target.Name
	}
	pl, err := newPlanned(o.Paths)
	if err != nil {
		return err
	}
	if err := sp.checkTarget(pl.sess.target); err != nil {
		return err
	}
	if head := pl.head(); sp.Head != "" && head != sp.Head {
		return sp.stale("HEAD moved from %s to %s", gitdiff.Short(sp.Head), gitdiff.Short(head))
	}
	return pushRun(pl, sp)
}
