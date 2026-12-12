package demo

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/rasalas/hoist/internal/app"
)

// menu shows everything there is to try, until the person leaves.
func (t *tour) menu() error {
	entries := Entries()
	m := app.Menu{Header: &app.Header{Command: "demo", Context: []string{about}}, Enter: "start", Leave: "leave"}
	for _, e := range entries {
		m.Rows = append(m.Rows, app.MenuRow{Group: e.Group, Text: e.Title, Command: e.Short(), About: e.Tip})
	}
	m.Rows = append(m.Rows, app.MenuRow{Gap: true, Text: "Open a shell in the sample project", About: "type the commands yourself; exit brings you back here"})
	for {
		i, err := t.choose(m)
		if err != nil || i < 0 {
			return err
		}
		m.Start = i
		var sc Scenario
		var step *Step
		if i == len(entries) {
			sc, _ = Find(ShellScenario)
		} else {
			sc, _ = Find(entries[i].Scenario)
			step = &entries[i].Step
		}
		back, err := t.play(sc, step)
		if err != nil || !back {
			return err
		}
	}
}

// start begins with a project instead of the menu, which "Back to the list"
// then opens.
func (t *tour) start(sc Scenario, step *Step) error {
	back, err := t.play(sc, step)
	if err != nil || !back {
		return err
	}
	return t.menu()
}

// choose asks in a menu: the row, -1 after esc.
func (t *tour) choose(m app.Menu) (int, error) {
	i, err := t.a.Ask.Choose(t.hup, m)
	if errors.Is(err, app.ErrCancelled) {
		return -1, errLeft
	}
	return i, err
}

// play sets up a project, runs step in it and then offers what makes sense
// next, with the project's state kept. Without a step it offers the project's
// own; the shell's project opens the shell. back is false when the person
// leaves the demo.
func (t *tour) play(sc Scenario, step *Step) (back bool, err error) {
	s, err := t.setup(sc)
	if err != nil {
		return false, err
	}
	defer t.discard(s)
	if step == nil && sc.Name == ShellScenario && t.o.Scenario == "" {
		err := t.openShell(s, sc, "exit brings you back to the list")
		return err == nil && t.hup.Err() == nil, err
	}
	p := &progress{sc: sc}
	for {
		if step != nil {
			if err := t.command(s, *step, p); err != nil {
				return false, err
			}
			if t.hup.Err() != nil {
				return false, nil
			}
		}
		steps := p.next()
		m := app.Menu{Title: "What next?", Enter: "run", Leave: "back to the list"}
		if p.last == nil {
			m.Title = sc.Summary
		}
		for _, st := range steps {
			m.Rows = append(m.Rows, app.MenuRow{Text: st.Title, Command: st.Short(), About: st.Tip})
		}
		shell := app.MenuRow{Gap: true, Text: "Open a shell here", About: "in this project, as you left it; exit brings you back to this menu"}
		if p.changed == pullConflict {
			shell = app.MenuRow{Text: "Resolve it in a shell", About: "remove the markers from the file in an editor, then hoist push"}
		}
		m.Rows = append(m.Rows, shell,
			app.MenuRow{Gap: p.changed == pullConflict, Text: "Back to the list", About: "everything there is to try; this project is removed"},
			app.MenuRow{Text: "Leave"})
		i, err := t.choose(m)
		switch {
		case err != nil:
			return false, err
		case i < 0 || i == len(steps)+1:
			return true, nil
		case i == len(steps):
			step = nil
			if err := t.openShell(s, sc, "exit brings you back to the menu"); err != nil || t.hup.Err() != nil {
				return false, err
			}
			p.markers(s.unresolved())
		case i == len(steps)+2:
			return false, nil
		default:
			step = &steps[i]
		}
	}
}

// command runs a step on the terminal and reports an exit status other than 0.
func (t *tour) command(s *Session, st Step, p *progress) error {
	args := append(t.o.Globals[:len(t.o.Globals):len(t.o.Globals)], st.Args...)
	t.a.Out.Emit(app.CommandLine{Text: "hoist " + strings.Join(args, " "), About: st.Tip})
	code, err := s.hoist(t.hup, t.a.RT, args)
	if err != nil {
		return app.Failure(err)
	}
	if ragged(st) {
		t.a.Out.Emit(app.Line{})
	}
	p.ran(st, code)
	p.markers(s.unresolved())
	if code != 0 {
		why := meaning(code)
		if code == app.ExitDrift && p.changed == pullConflict {
			why = "a file has to be resolved first"
		}
		t.a.Out.Emit(app.Remark{Text: fmt.Sprintf("exit code %d: %s", code, why), Gap: true})
	}
	return nil
}

// ragged reports whether a command's output ends without a blank line.
func ragged(st Step) bool {
	switch st.Args[0] {
	case "init", "ls":
		return true
	}
	return slices.Contains(st.Args, "--list") || slices.Contains(st.Args, "--json")
}

// meaning says in a few words what an exit status of hoist stands for.
func meaning(code int) string {
	switch code {
	case app.ExitFailure:
		return "it failed, the server is as it was"
	case app.ExitUsage:
		return "hoist did not run it"
	case app.ExitDrift:
		return "the server is not what hoist expected"
	case app.ExitInconsistent:
		return "the server needs a look"
	case app.ExitAbort, 129, 143: // ctrl+c, a hangup, SIGTERM
		return "cancelled"
	}
	return "it failed"
}

// progress is what a person did in a project so far.
type progress struct {
	sc      Scenario
	last    *Step
	code    int             // of last
	done    map[string]bool // the project's steps that ran, by line
	changed string          // the last command that changed the server or the project, a key of follow
	change  Step            // that command
	undone  *Step           // what a rollback took back
}

func (p *progress) ran(st Step, code int) {
	p.last, p.code = &st, code
	if code != 0 && code != app.ExitDrift && code != app.ExitInconsistent {
		return
	}
	if p.done == nil {
		p.done = map[string]bool{}
	}
	p.done[st.Line()] = true
	if code == app.ExitDrift || readOnly(st) {
		return
	}
	p.undone = nil
	if st.Args[0] == "rollback" && p.changed != "" {
		undone := p.change
		undone.Title = "Do it again"
		p.undone = &undone
	}
	p.changed, p.change = st.Args[0], st
	if line := strings.Join(st.Args, " "); follow[line] != nil {
		p.changed = line
	}
}

// markers notes whether a file of the project has conflict markers now: after
// hoist pull or p in a push, until a side was taken or a person resolved them.
func (p *progress) markers(left bool) {
	switch {
	case left:
		p.changed, p.undone = pullConflict, nil
	case p.changed == pullConflict:
		p.changed = "pull"
	}
}

// readOnly reports whether a command only shows something.
func readOnly(st Step) bool {
	switch st.Args[0] {
	case "status", "verify", "browse", "ls", "doctor":
		return true
	}
	return slices.ContainsFunc(flagsOf(st.Args), func(f string) bool { return f == "plan" || f == "dry-run" || f == "list" })
}

// flagsOf are the names of the long flags in args.
func flagsOf(args []string) []string {
	var out []string
	for _, a := range args {
		if f, ok := strings.CutPrefix(a, "--"); ok {
			f, _, _ = strings.Cut(f, "=")
			out = append(out, f)
		}
	}
	return out
}

var (
	status   = Step{Title: "See what git and the server say now", Args: args("status")}
	rollback = Step{Title: "Undo it", Args: args("rollback"), Tip: "puts the files back from the backup hoist made"}
	verify   = Step{Title: "Compare every file on the server", Args: args("verify")}
	look     = Step{Title: "Look around on the server", Args: args("browse"), Tip: "g downloads, e edits a file, n creates a folder, q leaves"}
	push     = Step{Title: "Push again", Args: args("push")}
)

// pullConflict is the state after hoist pull left conflict markers in a file.
const pullConflict = "pull conflict"

// follow is what makes sense after a command that changed something, by
// command or whole line; "" before any did.
var follow = map[string][]Step{
	"":         {status, look},
	"push":     {status, rollback, verify, look},
	"rollback": {push, status, look},
	"pull":     {Step{Title: "Push the merged file", Args: args("push")}, status},
	pullConflict: {
		Step{Title: "Take the server's version", Args: args("pull --theirs"), Tip: "the file with the markers is kept in .hoist/pulls/"},
		Step{Title: "Keep your version", Args: args("pull --ours"), Tip: "your file from before the pull, also from .hoist/pulls/"}},
	"pull --theirs":        {Step{Title: "Push your other files", Args: args("push")}, status},
	"pull --ours":          {Step{Title: "Push your version over the server's", Args: args("push")}, status},
	"get":                  {status, look},
	"clean":                {status, look},
	"clean --ignored":      {rollback, verify, look},
	"restore":              {verify, rollback, look},
	"edit":                 {rollback, look},
	"backup":               {Step{Title: "List the snapshots", Args: args("backup --list")}, look},
	"unlock":               {push, Step{Title: "Remove the temp files it left", Args: args("clean")}, status},
	"mark":                 {status, verify},
	"task":                 {status, look},
	"docroot":              {Step{Title: "Delete the old folder", Args: args("docroot --remove-old")}, look},
	"docroot --remove-old": {look},
	"init":                 {Step{Title: "Push everything for the first time", Args: args("push --all")}, status, look},
}

// maxNext limits the commands a menu offers after another one.
const maxNext = 5

// next are the commands to offer: again what was cancelled or failed, the
// project's steps not run yet, then what follows from the last change.
func (p *progress) next() []Step {
	if p.changed == pullConflict { // everything else waits for that
		return slices.Clone(follow[pullConflict])
	}
	var out []Step
	add := func(st Step) {
		if len(out) < maxNext && !slices.ContainsFunc(out, func(o Step) bool { return o.Line() == st.Line() }) {
			out = append(out, st)
		}
	}
	last, again := "", false
	if p.last != nil {
		last = p.last.Line()
		again = !p.done[last]
	}
	repeat := func() {
		if again {
			st := *p.last
			st.Title = "Run it again"
			add(st)
		}
	}
	if p.code != app.ExitFailure { // after a failure something else may help first
		repeat()
	}
	for _, st := range p.sc.Steps {
		if st.Line() == last || p.done[st.Line()] || st.First && p.changed != "" || st.Args[0] == "pull" && strings.HasPrefix(p.changed, "pull") {
			continue
		}
		for _, f := range follow[p.changed] {
			if p.changed != "" && f.Line() == st.Line() {
				st = f // what it shows is another thing now
			}
		}
		add(st)
	}
	repeat()
	if p.changed == "" && p.sc.Name == "init" {
		return out // nothing else runs without a config
	}
	for _, st := range follow[p.changed] {
		if p.undone != nil && st.Args[0] == "push" {
			st = *p.undone
		}
		if st.Line() != last {
			add(st)
		}
	}
	return out
}

// offer are the commands for a shell in a project: its steps, and what
// follows from the first of them.
func offer(sc Scenario) []Step {
	p := &progress{sc: sc}
	out := slices.Clone(sc.Steps)
	p.ran(sc.Steps[0], 0)
	p.markers(sc.Name == "drift-conflict") // its pull ends in one
	for _, st := range p.next() {
		if len(out) < maxNext && !slices.ContainsFunc(out, func(o Step) bool { return o.Line() == st.Line() }) {
			out = append(out, st)
		}
	}
	return out
}
