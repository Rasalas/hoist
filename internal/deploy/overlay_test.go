package deploy

import (
	"context"
	"testing"

	"github.com/rasalas/hoist/internal/gitdiff"
	"github.com/rasalas/hoist/internal/meta"
)

func TestOverlayDeletesRunOnlyWhenAPersonSelectsThem(t *testing.T) {
	t.Parallel()
	f := newFixture(t, map[string]string{"a.php": "A2"}, map[string]string{"www/a.php": "A1", "www/test.php": "T"})
	stray := del("test.php")
	stray.Overlay = true
	spec := Spec{Kind: KindDeploy, Target: "t", RemoteRoot: "www", Temp: true, Backups: Backups{Dir: t.TempDir()},
		Uploads: []Item{f.up("a.php", gitdiff.Modified)}, Deletes: []Item{stray}}
	var got MarkerInput
	spec.Marker = func(in MarkerInput) ([]byte, bool) { got = in; return nil, false }
	p, err := Prepare(context.Background(), f.srv, spec, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []ConfirmKind{ConfirmYes, ConfirmNone} {
		ch, err := p.Check(all(p, c))
		if err != nil || len(ch.Deletes) != 0 {
			t.Errorf("confirm %v: deletes %v, %v", c, ch.Deletes, err)
		}
	}
	a, err := Authorize(p, all(p, ConfirmInteractive))
	if err != nil {
		t.Fatal(err)
	}
	if _, dels := a.Selection(); len(dels) != 1 || a.Confirmed() != ConfirmInteractive {
		t.Fatalf("interactive selection: %v, %v", dels, a.Confirmed())
	}
	if out := Execute(context.Background(), a, nil); out.State != Complete {
		t.Fatalf("run: %+v", out)
	}
	if _, ok := f.srv.Get("www/test.php"); ok {
		t.Error("the selected overlay delete did not run")
	}
	if len(got.Deletes) != 1 || len(got.PlannedDeletes) != 1 || got.Confirm != ConfirmInteractive {
		t.Errorf("marker input: %+v", got)
	}
}

func TestOverlayNext(t *testing.T) {
	t.Parallel()
	e := func(s string) meta.OverlayFile { return meta.OverlayFile{SHA256: s, Size: 1} }
	prev := Overlay{"kept.php": e("k"), "fixed.php": e("f"), "again.php": e("a1"), "gone.php": e("g"), "left.php": e("l"), "risky.env": e("r")}
	stray := Item{Op: Delete, Rel: "left.php", Overlay: true}
	in := MarkerInput{
		Uploads:        []Item{{Rel: "fixed.php"}, {Rel: "new.php"}},
		Identical:      []Item{{Rel: "again.php"}},
		LeftOut:        []Item{{Rel: "risky.env"}},
		Deletes:        []Item{{Op: Delete, Rel: "gone.php", Overlay: true}},
		PlannedDeletes: []Item{{Op: Delete, Rel: "gone.php", Overlay: true}, stray},
	}
	dirty := Overlay{"new.php": e("n"), "again.php": e("a2")}

	want := Overlay{"kept.php": e("k"), "again.php": e("a2"), "new.php": e("n"), "left.php": e("l"), "risky.env": e("r")}
	if got := prev.Next(in, dirty); !got.Equal(want) {
		t.Errorf("without a person:\n got %v\nwant %v", got, want)
	}
	in.Confirm = ConfirmInteractive
	delete(want, "left.php")
	if got := prev.Next(in, dirty); !got.Equal(want) {
		t.Errorf("reviewed:\n got %v\nwant %v", got, want)
	}
	if len(prev) != 6 {
		t.Error("Next changed the previous overlay")
	}
}
