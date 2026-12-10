package deploy

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/rasalas/hoist/internal/gitdiff"
	"github.com/rasalas/hoist/internal/remote/remotetest"
)

// massFixture deletes old/0.php … old/<n-1>.php, renames a.php to b.php and
// changes the case of Foo.php.
func massFixture(t *testing.T, n int, lim *DeleteLimit) *Prepared {
	t.Helper()
	server := map[string]string{"www/a.php": "A", "www/Foo.php": "F"}
	var dels []Item
	for i := range n {
		server[fmt.Sprintf("www/old/%d.php", i)] = "x"
		dels = append(dels, del(fmt.Sprintf("old/%d.php", i)))
	}
	f := newFixture(t, map[string]string{"b.php": "A", "foo.php": "F"}, server)
	ren := f.up("b.php", gitdiff.Renamed)
	ren.OldRel = "a.php"
	pair := del("Foo.php")
	pair.CaseOf = "foo.php"
	spec := caseSpec(f, []Item{ren, f.up("foo.php", gitdiff.Renamed)}, append(dels, del("a.php"), pair))
	spec.DeleteLimit = lim
	p, err := Prepare(context.Background(), f.srv, spec, nil)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestMassDeleteCountsRealDeletes(t *testing.T) {
	t.Parallel()
	p := massFixture(t, 11, &DeleteLimit{Files: 10})
	md := p.MassDelete(p.Deletes())
	if md.Count != 11 || !md.Over || md.Folders(4) != "old/ 11" {
		t.Fatalf("%+v", md)
	}
	req := Request{Uploads: p.Uploads(), Deletes: p.Deletes(), Armed: true, Force: true, Confirm: ConfirmYes}
	var me *MassDeleteError
	if _, err := Authorize(p, req); !errors.As(err, &me) || me.Count != 11 {
		t.Fatalf("not refused: %v", err)
	}
	if _, err := p.Check(Request{Uploads: p.Uploads(), Deletes: p.Deletes()[:10], Armed: true}); err != nil {
		t.Errorf("10 deletes: %v", err)
	}
	req.AllowMassDelete = true
	if _, err := Authorize(p, req); err != nil {
		t.Fatalf("allowed: %v", err)
	}
	if p := massFixture(t, 10, &DeleteLimit{Files: 10}); p.MassDelete(p.Deletes()).Over {
		t.Errorf("the rename and the case pair counted: %+v", p.MassDelete(p.Deletes()))
	}
}

func TestMassDeletePercent(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		n     int
		lim   DeleteLimit
		over  bool
		share int
	}{
		{12, DeleteLimit{Percent: 20, Total: 100}, false, 12},
		{12, DeleteLimit{Percent: 20, Total: 50}, true, 24},
		{9, DeleteLimit{Percent: 20, Total: 20}, false, 45}, // fewer than MinPercentDeletes
		{12, DeleteLimit{Percent: 20}, false, 0},            // total unknown
		{60, DeleteLimit{}, false, 0},                       // both checks off
	} {
		p := massFixture(t, c.n, &c.lim)
		if md := p.MassDelete(p.Deletes()); md.Over != c.over || md.Percent != c.share {
			t.Errorf("%d deletes, %+v: %+v", c.n, c.lim, md)
		}
	}
	if md := massFixture(t, 60, nil).MassDelete(nil); md.Over {
		t.Errorf("no limit: %+v", md)
	}
}

func TestMassDeleteOnReleases(t *testing.T) {
	t.Parallel()
	mem := remotetest.NewShellMem(nil)
	remotetest.NewShell(mem)
	live := map[string]string{"index.php": "v1"}
	for i := range 12 {
		live[fmt.Sprintf("lib/%d.php", i)] = fmt.Sprintf("lib %d", i)
		live[fmt.Sprintf("vendor/%d.php", i)] = "dep"
	}
	if out := runRelease(t, mem, releaseSpec(t, "20261210T090000Z-aaaaaaa", releaseTree(t, live), ReleasePlan{}), false); out.State != Complete {
		t.Fatalf("first release: %+v", out)
	}
	// lib/ moves to src/ and one file goes; vendor/ is build output.
	next := map[string]string{"index.php": "v2"}
	for i := range 11 {
		next[fmt.Sprintf("src/%d.php", i)] = fmt.Sprintf("lib %d", i)
	}
	spec := releaseSpec(t, "20261210T100000Z-bbbbbbb", releaseTree(t, next), ReleasePlan{})
	spec.DeleteLimit = &DeleteLimit{Files: 5, Percent: 20, Ignore: func(rel string) bool { return strings.HasPrefix(rel, "vendor/") }}
	p, err := Prepare(context.Background(), mem, spec, func(int, int) {})
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Deletes()) != 24 {
		t.Fatalf("deletes %d", len(p.Deletes()))
	}
	if md := p.MassDelete(p.Deletes()); md.Over || md.Count != 1 || md.Total != 13 || md.Paths[0] != "lib/11.php" {
		t.Fatalf("moves counted: %+v", md)
	}
	spec.DeleteLimit.Ignore = nil
	spec.Release.ID = "20261210T110000Z-ccccccc"
	if p, err = Prepare(context.Background(), mem, spec, func(int, int) {}); err != nil {
		t.Fatal(err)
	}
	var me *MassDeleteError
	if _, err := Authorize(p, Request{Confirm: ConfirmInteractive}); !errors.As(err, &me) || me.Count != 13 || me.Total != 25 {
		t.Fatalf("not refused: %v", err)
	}
}
