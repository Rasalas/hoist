package demo

import (
	"slices"
	"testing"

	"github.com/rasalas/hoist/internal/app"
)

func lines(steps []Step) []string {
	var out []string
	for _, s := range steps {
		out = append(out, s.Title+": "+s.Line())
	}
	return out
}

// What the menu offers depends on what ran and how it ended.
func TestNextSteps(t *testing.T) {
	t.Parallel()
	step := func(line string) Step { return Step{Title: line, Args: args(line)} }
	type ran struct {
		line string
		code int
	}
	const conflict = 1000 // exit 3, and markers in a file
	for _, c := range []struct {
		name     string
		scenario string
		ran      []ran
		want     string // the first offer
		not      string // a command that is not offered
	}{
		{"cancelled", "push", []ran{{"push", app.ExitAbort}}, "Run it again: hoist push", "hoist rollback"},
		{"pushed", "push", []ran{{"push", 0}}, "See what git and the server say now: hoist status", "hoist push"},
		{"another step of the project", "long", []ran{{"push", 0}}, "Remove ignored files from the server: hoist clean --ignored", "hoist push"},
		{"removed ignored files", "long", []ran{{"push", 0}, {"clean --ignored", 0}}, "Undo it: hoist rollback", "hoist clean --ignored"},
		{"replaced the web folder", "docroot", []ran{{"docroot", 0}}, "Delete the old folder: hoist docroot --remove-old", "hoist docroot"},
		{"looked after a push", "push", []ran{{"push", 0}, {"status", 0}}, "Undo it: hoist rollback", "hoist status"},
		{"rolled back", "rollback", []ran{{"rollback", 0}, {"status", 0}}, "List the pushes you can undo: hoist rollback --list", "hoist status"},
		{"took a restore back", "edited", []ran{{"verify --extra", 3}, {"restore", 0}, {"rollback", 0}}, "Do it again: hoist restore", "hoist push"},
		{"locked", "locked", []ran{{"push", app.ExitFailure}}, "Remove the lock of a push that died: hoist unlock", "hoist rollback"},
		{"unlocked", "locked", []ran{{"push", app.ExitFailure}, {"unlock", 0}}, "Push again: hoist push", "hoist unlock"},
		{"only a plan", "push", []ran{{"push --plan", 0}}, "Push a few changes: hoist push", "hoist rollback"},
		{"live but a task failed", "release-fail-after", []ran{{"push", app.ExitInconsistent}}, "See what git and the server say now: hoist status", "hoist push"},
		{"merged", "drift", []ran{{"pull", 0}}, "Push the merged file: hoist push", "hoist pull"},
		{"a conflict", "drift-conflict", []ran{{"pull", conflict}}, "Take the server's version: hoist pull --theirs", "hoist push"},
		{"p ended in a conflict", "drift-conflict", []ran{{"push", conflict}}, "Take the server's version: hoist pull --theirs", "hoist pull"},
		{"took the server's side", "drift-conflict", []ran{{"pull", conflict}, {"pull --theirs", 0}}, "Push your other files: hoist push", "hoist pull --ours"},
		{"kept the own side", "drift-conflict", []ran{{"push", conflict}, {"pull --ours", 0}}, "Push your version over the server's: hoist push", "hoist pull --ours"},
		{"resolved in a shell", "drift-conflict", []ran{{"pull", conflict}, {"", 0}}, "Push the merged file: hoist push", "hoist pull --theirs"},
		{"no config yet", "init", []ran{{"init", app.ExitAbort}}, "Run it again: hoist init", "hoist status"},
	} {
		sc, _ := Find(c.scenario)
		p := &progress{sc: sc}
		for _, r := range c.ran {
			code := r.code
			if code == conflict {
				code = app.ExitDrift
			}
			if r.line != "" { // "" is a shell
				p.ran(step(r.line), code)
			}
			p.markers(r.code == conflict)
		}
		got := p.next()
		if l := lines(got); len(l) == 0 || l[0] != c.want {
			t.Errorf("%s: %q first, want %q", c.name, l, c.want)
		}
		if slices.ContainsFunc(got, func(s Step) bool { return s.Line() == c.not }) {
			t.Errorf("%s: offers %s", c.name, c.not)
		}
	}
}

// The titles and commands of the menu fit a terminal of 80 columns.
func TestMenuRowsAreShort(t *testing.T) {
	t.Parallel()
	for _, sc := range Scenarios() {
		for _, s := range sc.Steps {
			if len(s.Title) > 46 || len(s.Short()) > 30 || len(s.Tip) > 76 {
				t.Errorf("%s: %q, %q or %q is too long", sc.Name, s.Title, s.Short(), s.Tip)
			}
		}
	}
	if n := len(Entries()); n > 18 {
		t.Errorf("%d entries do not fit a terminal of 30 rows", n)
	}
}
