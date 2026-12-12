package cmd

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/rasalas/hoist/internal/app"
	"github.com/rasalas/hoist/internal/ui/presenter"
)

// looker keeps the review it is asked and cancels it.
type looker struct {
	app.Interactor
	seen *app.Review
}

func (l looker) Review(_ context.Context, r app.Review) (app.Selection, bool, error) {
	*l.seen = r
	return app.Selection{}, true, app.ErrCancelled
}

// reviewOf runs a push in dir until it asks and returns the review.
func reviewOf(t *testing.T, dir string, o app.PushOptions) app.Review {
	t.Helper()
	rt := *testRuntime(t)
	var out bytes.Buffer
	rt.Stdout, rt.Stderr, rt.Dir = &out, &out, dir
	pr, ix := presenter.New(&rt, presenter.Options{})
	var seen app.Review
	a := &app.App{RT: &rt, Out: pr, Ask: looker{ix, &seen}}
	if err := a.Push(context.Background(), o); !errors.Is(err, app.ErrCancelled) {
		t.Fatalf("%v\n%s", err, out.String())
	}
	if seen.Card == nil {
		t.Fatal("the review has no card")
	}
	return seen
}

func notes(p app.Plan) string {
	var out []string
	for _, n := range p.Notes {
		out = append(out, strings.Join(n.Text, " "))
	}
	return strings.Join(out, "\n")
}

// The card of a review counts the selection, and its notes follow it.
func TestReviewCardFollowsTheSelection(t *testing.T) {
	t.Parallel()
	dir := riskyProject(t, "")
	fakeServer(t, atBase())
	r := reviewOf(t, dir, app.PushOptions{})
	card := func(sel func(app.File) bool) (string, string) {
		files := make([]bool, len(r.Plan.Files))
		for i, f := range r.Plan.Files {
			files[i] = sel(f)
		}
		p := r.Card(app.Selection{Files: files, Deletes: make([]bool, len(r.Plan.Deletes))})
		return strings.Join(p.Meta, "|"), notes(p)
	}
	n := len(r.Plan.Files)
	meta, text := card(func(f app.File) bool { return f.Risky == "" })
	if !strings.Contains(meta, fmt.Sprintf("|%d of %d files|", n-1, n)) || !strings.Contains(text, "1 risky file left out on LIVE") {
		t.Errorf("without the dump: %q\n%s", meta, text)
	}
	meta, text = card(func(app.File) bool { return true })
	if !strings.Contains(meta, fmt.Sprintf("|%d files|", n)) || strings.Contains(text, "left out") || !strings.Contains(text, "1 risky file: ") {
		t.Errorf("with the dump: %q\n%s", meta, text)
	}
}

func TestReviewCardNamesMassDeletes(t *testing.T) {
	t.Parallel()
	dir, _ := massProject(t, 40, 30, "")
	r := reviewOf(t, dir, app.PushOptions{Delete: true})
	all := make([]bool, 30)
	for i := range all {
		all[i] = true
	}
	few := make([]bool, 30)
	few[0] = true
	for _, c := range []struct {
		what      string
		sel       app.Selection
		want, not string
	}{
		{"all", app.Selection{Deletes: all}, "30 deletes", "confirmed"},
		{"confirmed", app.Selection{Deletes: all, AllowMassDelete: true}, "confirmed in the review", "wrong branch"},
		{"one", app.Selection{Deletes: few}, "", "unusually many"},
	} {
		p := r.Card(c.sel)
		if text := notes(p); !strings.Contains(text, c.want) || strings.Contains(text, c.not) {
			t.Errorf("%s: notes\n%s", c.what, text)
		}
		if c.what == "one" && !strings.Contains(strings.Join(p.Meta, "|"), "1 of 30 files") {
			t.Errorf("one: meta %v", p.Meta)
		}
	}
}
