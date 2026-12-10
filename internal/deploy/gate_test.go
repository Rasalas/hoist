package deploy

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rasalas/hoist/internal/gitdiff"
)

// gateFixture prepares an upload of a.php (server: A1, base A1) and a delete of old.php.
func gateFixture(t *testing.T, live bool, server map[string]string) (*fixture, *Prepared) {
	t.Helper()
	f := newFixture(t, map[string]string{"a.php": "A2"}, server)
	spec := Spec{Kind: KindDeploy, Target: "t", Live: live, RemoteRoot: "www", Temp: true, Backups: Backups{Dir: t.TempDir()},
		Uploads: []Item{f.up("a.php", gitdiff.Modified)}, Deletes: []Item{del("old.php")},
		Base: baseOf(map[string]string{"a.php": "A1", "old.php": "O"})}
	p, err := Prepare(context.Background(), f.srv, spec, nil)
	if err != nil {
		t.Fatal(err)
	}
	return f, p
}

func all(p *Prepared, c ConfirmKind) Request {
	return Request{Uploads: p.Uploads(), Deletes: p.Deletes(), Armed: true, Confirm: c}
}

func TestExecuteNeedsAnApproval(t *testing.T) {
	t.Parallel()
	f, p := gateFixture(t, false, map[string]string{"www/a.php": "A1", "www/old.php": "O"})
	if out := Execute(context.Background(), Approval{}, nil); !errors.Is(out.Err, ErrNotApproved) || out.State != Unchanged {
		t.Fatalf("zero approval: %+v", out)
	}
	if out := Execute(context.Background(), Approval{s: &sealed{}}, nil); !errors.Is(out.Err, ErrNotApproved) {
		t.Fatalf("forged approval: %+v", out)
	}
	forged := &Job{RemoteRoot: "www", Uploads: p.Uploads(), Inspection: p.insp, Temp: true}
	if out := (FilePhase{}).Execute(context.Background(), f.srv, forged, nil); !errors.Is(out.Err, ErrNotApproved) || len(f.srv.Paths()) != 2 {
		t.Fatalf("a strategy ran a job the gate did not build: %+v", out)
	}
	if _, err := Authorize(nil, Request{Confirm: ConfirmYes}); err == nil {
		t.Error("Authorize(nil) passed")
	}
	if _, err := Authorize(&Prepared{}, Request{Confirm: ConfirmYes}); err == nil {
		t.Error("an uninspected Prepared passed")
	}
	if got := mustGet(t, f, "www/a.php"); got != "A1" {
		t.Fatalf("server changed: %q", got)
	}

	a, err := Authorize(p, all(p, ConfirmYes))
	if err != nil {
		t.Fatal(err)
	}
	second, err := Authorize(p, all(p, ConfirmYes))
	if err != nil {
		t.Fatal(err)
	}
	if out := Execute(context.Background(), a, nil); out.State != Complete {
		t.Fatalf("run: %+v", out)
	}
	if out := Execute(context.Background(), a, nil); !errors.Is(out.Err, ErrApprovalUsed) {
		t.Errorf("reused approval: %+v", out)
	}
	if out := Execute(context.Background(), second, nil); !errors.Is(out.Err, ErrApprovalUsed) {
		t.Errorf("second approval of an executed run: %+v", out)
	}
	if !p.Executed() || !p.Kept() {
		t.Errorf("executed %v kept %v", p.Executed(), p.Kept())
	}
}

func TestAuthorizeRejectsForeignItems(t *testing.T) {
	t.Parallel()
	f, p := gateFixture(t, false, map[string]string{"www/a.php": "A1", "www/old.php": "O"})
	other := p.Uploads()[0]
	other.Local = filepath.Join(f.local, "elsewhere.php")
	for name, req := range map[string]Request{
		"changed source":   {Uploads: []Item{other}, Confirm: ConfirmYes},
		"unknown upload":   {Uploads: []Item{{Op: Upload, Rel: "x.php", Remote: "www/x.php"}}, Confirm: ConfirmYes},
		"unknown delete":   {Deletes: []Item{del("x.php")}, Armed: true, Confirm: ConfirmYes},
		"unknown leftover": {Clean: true, Leftovers: []string{"www/.x.php.hoist-0a0b0c0d.tmp"}, Confirm: ConfirmYes},
	} {
		if _, err := Authorize(p, req); err == nil {
			t.Errorf("%s passed", name)
		}
	}
}

func TestDeletesNeedArming(t *testing.T) {
	t.Parallel()
	f, p := gateFixture(t, false, map[string]string{"www/a.php": "A1", "www/old.php": "O"})
	req := all(p, ConfirmYes)
	req.Armed = false
	a, err := Authorize(p, req)
	if err != nil {
		t.Fatal(err)
	}
	if ups, dels := a.Selection(); len(ups) != 1 || len(dels) != 0 {
		t.Fatalf("selection %v %v", ups, dels)
	}
	if out := Execute(context.Background(), a, nil); out.State != Complete {
		t.Fatalf("run: %+v", out)
	}
	if got := mustGet(t, f, "www/old.php"); got != "O" {
		t.Error("an unarmed delete ran")
	}
}

func TestDriftBlocksUnlessForced(t *testing.T) {
	t.Parallel()
	_, p := gateFixture(t, false, map[string]string{"www/a.php": "hotfix", "www/old.php": "O"})
	var drift *DriftError
	if _, err := Authorize(p, all(p, ConfirmYes)); !errors.As(err, &drift) || len(drift.States) != 1 || drift.States[0].Item.Rel != "a.php" {
		t.Fatalf("drift: %v", err)
	}
	// Leaving the drifted file out passes.
	if _, err := Authorize(p, Request{Deletes: p.Deletes(), Armed: true, Confirm: ConfirmYes}); err != nil {
		t.Errorf("without the drifted file: %v", err)
	}
	req := all(p, ConfirmYes)
	req.Force = true
	a, err := Authorize(p, req)
	if err != nil || len(a.Forced()) != 1 {
		t.Fatalf("forced: %v %v", a.Forced(), err)
	}
}

func TestLiveConfirmation(t *testing.T) {
	t.Parallel()
	server := map[string]string{"www/a.php": "A1", "www/old.php": "O"}
	_, p := gateFixture(t, true, server)
	if _, err := Authorize(p, all(p, ConfirmNone)); !errors.Is(err, ErrUnconfirmed) {
		t.Errorf("unconfirmed: %v", err)
	}
	if _, err := Authorize(p, all(p, ConfirmYes)); !errors.Is(err, ErrYesOnLive) {
		t.Errorf("--yes on LIVE: %v", err)
	}
	if _, err := Authorize(p, all(p, ConfirmInteractive)); err != nil {
		t.Errorf("interactive: %v", err)
	}
	if _, err := Authorize(p, Request{Confirm: ConfirmPlan}); err == nil {
		t.Error("ConfirmPlan without a plan passed")
	}

	sp, err := p.Snapshot(true)
	if err != nil {
		t.Fatal(err)
	}
	sp.ID = "p1"
	a, err := Authorize(p, Request{Armed: true, Confirm: ConfirmPlan, Plan: &sp})
	if err != nil {
		t.Fatalf("matching plan: %v", err)
	}
	if ups, dels := a.Selection(); len(ups) != 1 || len(dels) != 1 {
		t.Errorf("plan selection %v %v", ups, dels)
	}
	// The plan decides the selection, not the request.
	if a, err := Authorize(p, Request{Armed: true, Confirm: ConfirmPlan, Plan: &sp, Uploads: nil}); err != nil {
		t.Error(err)
	} else if ups, _ := a.Selection(); len(ups) != 1 {
		t.Errorf("plan uploads %v", ups)
	}

	var stale *PlanStaleError
	if _, err := Authorize(p, Request{Armed: false, Confirm: ConfirmPlan, Plan: &sp}); !errors.As(err, &stale) {
		t.Errorf("armed differently: %v", err)
	}
	local := sp
	local.Uploads = append([]PlanItem{}, sp.Uploads...)
	local.Uploads[0].Local = strings.Repeat("0", 64)
	if _, err := Authorize(p, Request{Armed: true, Confirm: ConfirmPlan, Plan: &local}); !errors.As(err, &stale) {
		t.Errorf("local change: %v", err)
	}

	// The server changes between --plan and --apply.
	server["www/old.php"] = "edited"
	_, p2 := gateFixture(t, true, server)
	var drift *PlanDriftError
	if _, err := Authorize(p2, Request{Armed: true, Confirm: ConfirmPlan, Plan: &sp}); !errors.As(err, &drift) {
		t.Errorf("server change: %v", err)
	}
}

// Two server files that differ only in letter case must not share a backup
// copy on a case-insensitive disk (ADR 025).
func TestCaseCollidingBackupsRollBack(t *testing.T) {
	t.Parallel()
	f := newFixture(t, map[string]string{"one.php": "new upper", "two.php": "new lower"},
		map[string]string{"www/Foo.php": "old upper", "www/foo.php": "old lower"})
	upper, lower := f.up("one.php", gitdiff.Modified), f.up("two.php", gitdiff.Modified)
	upper.Rel, upper.Remote = "Foo.php", "www/Foo.php"
	lower.Rel, lower.Remote = "foo.php", "www/foo.php"
	backups := Backups{Dir: t.TempDir()}
	p, err := Prepare(context.Background(), f.srv, Spec{Kind: KindDeploy, Target: "t", RemoteRoot: "www", Temp: true, Backups: backups,
		Uploads: []Item{upper, lower}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if a, b := p.State(upper).Saved, p.State(lower).Saved; a != "files/Foo.php" || !strings.HasPrefix(b, "case/") {
		t.Fatalf("saved as %q and %q", a, b)
	}
	a, err := Authorize(p, all(p, ConfirmYes))
	if err != nil {
		t.Fatal(err)
	}
	if out := Execute(context.Background(), a, nil); out.State != Complete {
		t.Fatalf("deploy: %+v", out)
	}
	m, err := backups.Load(p.BackupID())
	if err != nil {
		t.Fatal(err)
	}
	rp, err := (FilePhase{}).PlanRollback(m, backups.Path(m.ID))
	if err != nil {
		t.Fatal(err)
	}
	rb, err := Prepare(context.Background(), f.srv, Spec{Kind: KindRollback, Target: "t", RemoteRoot: "www", Temp: true, Backups: backups,
		Uploads: rp.Uploads, Base: func(it Item) (Expect, error) { return rp.Expect[it.Remote], nil }}, nil)
	if err != nil {
		t.Fatal(err)
	}
	ra, err := Authorize(rb, all(rb, ConfirmYes))
	if err != nil {
		t.Fatal(err)
	}
	if out := Execute(context.Background(), ra, nil); out.State != Complete {
		t.Fatalf("rollback: %+v", out)
	}
	if u, l := mustGet(t, f, "www/Foo.php"), mustGet(t, f, "www/foo.php"); u != "old upper" || l != "old lower" {
		t.Errorf("after rollback Foo.php=%q foo.php=%q", u, l)
	}
}

func mustGet(t *testing.T, f *fixture, p string) string {
	t.Helper()
	s, ok := f.srv.Get(p)
	if !ok {
		t.Fatalf("%s missing", p)
	}
	return s
}

func TestRiskyUploadsNotRunOnLiveAreLeftOut(t *testing.T) {
	t.Parallel()
	f := newFixture(t, map[string]string{"a.php": "A2", "dump.sql": "D"}, map[string]string{"www/a.php": "A1"})
	risky := f.up("dump.sql", gitdiff.Added)
	risky.Risky = "*.sql"
	spec := Spec{Kind: KindDeploy, Target: "t", Live: true, RemoteRoot: "www", Temp: true, Backups: Backups{Dir: t.TempDir()},
		Uploads: []Item{f.up("a.php", gitdiff.Modified), risky}}
	p, err := Prepare(context.Background(), f.srv, spec, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name    string
		ups     []Item
		allow   bool
		run     int
		leftOut int
	}{
		{"not allowed", p.Uploads(), false, 1, 1},
		{"deselected in the review", p.Uploads()[:1], true, 1, 1},
		{"chosen", p.Uploads(), true, 2, 0},
	} {
		a, err := Authorize(p, Request{Uploads: c.ups, AllowRisky: c.allow, Confirm: ConfirmInteractive})
		if err != nil {
			t.Fatal(err)
		}
		ups, _ := a.Selection()
		if len(ups) != c.run || len(a.RiskyLeftOut()) != c.leftOut {
			t.Errorf("%s: runs %d, left out %v", c.name, len(ups), a.RiskyLeftOut())
		}
	}
}
