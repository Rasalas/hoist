package demo

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/rasalas/hoist/internal/app"
)

// Options are the flags and arguments of hoist demo.
type Options struct {
	Scenario string   // --scenario: the sample project instead of the one that fits
	Args     []string // the hoist command to run, by its name and arguments
	Flags    []string // the names of the flags in Args
	Globals  []string // hoist's global flags, passed on to the command
	Shell    bool     // start a shell in the project
	List     bool     // print what there is to try
	Fast     bool     // no simulated latency
	Keep     bool     // keep the project's folder
	NoRC     bool     // a shell without the user's rc files (recordings, agents)
	// Hangup ends what runs in the demo (a closed terminal); nil never does.
	Hangup context.Context
	// Interrupt starts a context that ctrl+c ends too, for the setup; the
	// commands and menus handle ctrl+c themselves.
	Interrupt func() (context.Context, context.CancelFunc)
}

// about is the line that explains hoist demo.
const about = "sample project, simulated server; nothing reaches the network"

// ErrNested is returned for demo commands inside a demo shell.
var ErrNested = errors.New("already inside a hoist demo: type the command itself (hoist demo lists what to try here), or leave with exit first")

// tour is one run of hoist demo.
type tour struct {
	a    *app.App
	o    Options
	hup  context.Context
	used bool // a project was set up
}

// Run is hoist demo: a menu of what there is to try, one hoist command or a
// shell, each in a fresh sample project that is removed afterwards. Without a
// terminal it asks nothing: it lists, or runs the command and ends with its
// exit status.
func Run(a *app.App, o Options) error {
	t := &tour{a: a, o: o, hup: o.Hangup}
	if t.hup == nil {
		t.hup = context.Background()
	}
	if o.Interrupt == nil {
		t.o.Interrupt = func() (context.Context, context.CancelFunc) { return context.WithCancel(t.hup) }
	}
	if a.RT.Getenv(EnvVar) != "" {
		return t.inside()
	}
	bare := len(o.Args) == 0 && !o.Shell
	sc, step, err := t.scenario()
	switch {
	case err != nil:
		return err
	case o.List || bare && !a.Interactive:
		t.list(sc)
		return nil
	case a.RT.Attached == nil:
		return app.Usagef("hoist demo needs a process it can run commands in")
	}
	removeStale(a.RT.TempDir)
	switch {
	case o.Shell:
		err = t.shell(sc)
	case !a.Interactive:
		return t.once(sc, step)
	case bare && sc.Name == "":
		err = t.menu()
	case bare:
		err = t.start(sc, nil)
	default:
		err = t.start(sc, &step)
	}
	if t.hup.Err() != nil {
		return app.Silent(app.ExitAbort)
	}
	if t.used && !o.Keep && (err == nil || errors.Is(err, errLeft)) {
		a.Out.Emit(app.Pass{Text: "Left the demo and removed its folder"})
	}
	if errors.Is(err, errLeft) {
		return app.Silent(app.ExitAbort)
	}
	return err
}

// errLeft is ctrl+c in a menu: leave the demo, exit 130.
var errLeft = errors.New("left with ctrl+c")

// scenario finds the project and the command to start with; the zero
// Scenario means all of them.
func (t *tour) scenario() (Scenario, Step, error) {
	var sc Scenario
	var step Step
	if t.o.Scenario != "" {
		var ok bool
		if sc, ok = Find(t.o.Scenario); !ok {
			var names []string
			for _, s := range Scenarios() {
				names = append(names, s.Name)
			}
			return sc, step, app.Usagef("unknown demo scenario %q; there are %s", t.o.Scenario, strings.Join(names, ", "))
		}
	}
	if t.o.Shell && sc.Name == "" {
		sc, _ = Find(ShellScenario)
	}
	if len(t.o.Args) == 0 {
		return sc, step, nil
	}
	found, known, ok := For(t.o.Args[0], t.o.Flags)
	if !ok {
		return sc, step, app.Usagef("hoist %s has nothing to show in a demo", t.o.Args[0])
	}
	if sc.Name == "" {
		sc = found
	}
	step = Step{Args: t.o.Args}
	if len(t.o.Args) == 1 && known.Needs {
		step.Args = known.Args
	}
	for _, st := range sc.Steps {
		if st.Line() == step.Line() {
			step = st
		}
	}
	return sc, step, nil
}

// setup makes a fresh project; ctrl+c stops it.
func (t *tour) setup(sc Scenario) (*Session, error) {
	ctx, stop := t.o.Interrupt()
	defer stop()
	if t.a.Interactive {
		t.a.Out.Emit(app.Busy{Text: "Setting up the sample project and the simulated server", Ellipsis: true})
		defer t.a.Out.Emit(app.Idle{})
	}
	s, err := Setup(ctx, t.a.RT, t.a.RT.TempDir, sc, t.o.Fast)
	switch {
	case ctx.Err() != nil:
		if err == nil {
			_ = s.remove()
		}
		return nil, app.Cancelled(ctx.Err())
	case err != nil:
		return nil, app.Failure(err)
	}
	t.used = true
	return s, nil
}

// discard removes a project, or with --keep says where it is.
func (t *tour) discard(s *Session) {
	if t.o.Keep {
		where := []string{"Kept the demo in " + s.Dir, "Continue with: cd " + s.Project() + " && " + EnvVar + "=" + s.Dir + " hoist status"}
		if t.a.Interactive || t.o.Shell {
			t.a.Out.Emit(app.Pass{Text: where[0]})
			t.a.Out.Emit(app.Info{Text: where[1], Now: true})
		} else { // stdout belongs to the command
			t.a.Out.Emit(app.Fail{Lines: where})
		}
		return
	}
	if err := s.remove(); err != nil {
		t.a.Out.Emit(app.Warn{Text: "could not remove the demo folder " + s.Dir + " (" + err.Error() + "); the next hoist demo removes what is left", Now: true})
	}
}

// once runs a command without a terminal: its output, its exit status.
func (t *tour) once(sc Scenario, step Step) error {
	s, err := t.setup(sc)
	if err != nil {
		return err
	}
	defer t.discard(s)
	code, err := s.hoist(t.hup, t.a.RT, append(t.o.Globals[:len(t.o.Globals):len(t.o.Globals)], step.Args...))
	switch {
	case t.hup.Err() != nil:
		return app.Silent(app.ExitAbort)
	case err != nil:
		return app.Failure(err)
	case code != 0:
		return app.Silent(code)
	}
	return nil
}

// shell starts a shell in a fresh project.
func (t *tour) shell(sc Scenario) error {
	s, err := t.setup(sc)
	if err != nil {
		return err
	}
	defer t.discard(s)
	leave := "exit leaves the demo and deletes its folder"
	if t.o.Keep {
		leave = "exit leaves the demo; the folder stays (--keep)"
	}
	return t.openShell(s, sc, leave)
}

func (t *tour) openShell(s *Session, sc Scenario, leave string) error {
	t.a.Out.Emit(app.Header{Command: "demo", Context: []string{"shell"}})
	t.card(s, sc, leave)
	cmd, err := s.shell(t.hup, t.a.RT, t.o.NoRC)
	if err != nil {
		return app.Failure(err)
	}
	_ = t.a.RT.Attached(cmd) // the shell's exit status is the last command's
	t.a.Out.Emit(app.Line{})
	return nil
}

// card lists the commands to try in a project.
func (t *tour) card(s *Session, sc Scenario, leave string) {
	notes := []app.Note{
		{Tone: app.ToneText, Text: []string{sc.Summary}},
		{Tone: app.ToneMuted, Text: []string{"project " + s.Project()}},
		{Tone: app.ToneMuted, Text: []string{"server " + Host + ", simulated on this machine; nothing reaches the network"}},
		{Tone: app.ToneText, Text: []string{"Try one after another:"}},
	}
	steps := offer(sc)
	w := 0
	for _, st := range steps {
		w = max(w, len(st.Short()))
	}
	for _, st := range steps {
		notes = append(notes, app.Note{Tone: app.ToneText, Text: []string{fmt.Sprintf("  %-*s  %s", w, st.Short(), st.Title)}})
	}
	t.a.Out.Emit(app.Message{Kind: app.MessagePlan, Title: []string{"Demo", sc.Name}, Notes: append(notes, app.Note{Tone: app.ToneMuted, Text: []string{leave}})})
}

// inside answers hoist demo in a demo shell: what to try in this project.
func (t *tour) inside() error {
	s, err := Open(t.a.RT.Getenv(EnvVar))
	if err != nil {
		return app.Usage(err)
	}
	if len(t.o.Args) > 0 || t.o.Shell || t.o.Scenario != "" {
		return app.Usage(ErrNested)
	}
	sc, ok := Find(s.Scenario())
	if !ok {
		return app.Usage(ErrNested)
	}
	t.a.Out.Emit(app.Header{Command: "demo", Context: []string{"you are in it"}})
	t.card(s, sc, "exit leaves this shell")
	return nil
}

// list prints what there is to try and how to start it, all of it or one
// project's.
func (t *tour) list(only Scenario) {
	out := t.a.Out
	type row struct{ title, line string }
	blocks := []struct {
		name string
		rows []row
	}{}
	start := func(sc Scenario, st Step) string {
		bare := st.Args
		if st.Needs {
			bare = st.Args[:1]
		}
		if f, _, _ := For(st.Args[0], flagsOf(st.Args)); only.Name == "" && f.Name == sc.Name {
			return "hoist demo " + strings.Join(bare, " ")
		}
		return "hoist demo --scenario " + sc.Name + " " + strings.Join(bare, " ")
	}
	add := func(name string, sc Scenario, st Step) {
		if n := len(blocks); n == 0 || blocks[n-1].name != name {
			blocks = append(blocks, struct {
				name string
				rows []row
			}{name: name})
		}
		b := &blocks[len(blocks)-1]
		b.rows = append(b.rows, row{st.Title, start(sc, st)})
	}
	if only.Name != "" {
		for _, st := range only.Steps {
			add(only.Summary, only, st)
		}
	} else {
		for _, e := range Entries() {
			sc, _ := Find(e.Scenario)
			add(e.Group, sc, e.Step)
		}
		for _, sc := range Scenarios() {
			for _, st := range sc.Steps {
				if f, _, _ := For(st.Args[0], flagsOf(st.Args)); st.Group == "" && f.Name == sc.Name {
					add("More commands", sc, st)
				}
			}
		}
	}
	w := 0
	for _, b := range blocks {
		for _, r := range b.rows {
			w = max(w, len(r.title))
		}
	}
	out.Emit(app.Header{Command: "demo", Context: []string{about}})
	for _, b := range blocks {
		out.Emit(app.Line{Text: "  " + b.name})
		for _, r := range b.rows {
			out.Emit(app.Line{Text: fmt.Sprintf("    %-*s  %s", w, r.title, r.line)})
		}
		out.Emit(app.Line{})
	}
	if only.Name == "" {
		out.Emit(app.Remark{Text: "On a terminal, hoist demo lets you choose. hoist demo shell opens a shell in a sample project."})
	}
}

// remove deletes the session folder. The session file is marked first and
// goes last, so the next start finds a folder Windows kept (a process still
// works in it) and removes it then.
func (s *Session) remove() error {
	s.state.Removing = true
	_ = s.save()
	err := removeExcept(s.Dir, sessionFile)
	// On Windows, processes the shell's job just ended may still hold files.
	for i := 0; err != nil && runtime.GOOS == "windows" && i < 10; i++ {
		time.Sleep(100 * time.Millisecond)
		err = removeExcept(s.Dir, sessionFile)
	}
	if err != nil {
		return err
	}
	return os.RemoveAll(s.Dir)
}

// removeExcept removes everything in dir but keep.
func removeExcept(dir, keep string) error {
	es, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	var errs []error
	for _, e := range es {
		if e.Name() != keep {
			errs = append(errs, os.RemoveAll(filepath.Join(dir, e.Name())))
		}
	}
	return errors.Join(errs...)
}

// removeStale removes what earlier demos in parent left while removing their
// folder: only hoist-demo-* folders whose session file says so.
func removeStale(parent string) {
	if parent == "" {
		parent = os.TempDir()
	}
	dirs, _ := filepath.Glob(filepath.Join(parent, dirPrefix+"*"))
	for _, d := range dirs {
		if fi, err := os.Lstat(d); err != nil || !fi.IsDir() {
			continue
		}
		s, err := Open(d)
		if err != nil || !s.state.Removing {
			continue
		}
		if removeExcept(d, sessionFile) == nil {
			_ = os.RemoveAll(d)
		}
	}
}
