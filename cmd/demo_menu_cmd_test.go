package cmd

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/rasalas/hoist/internal/app"
	"github.com/rasalas/hoist/internal/demo"
)

// exited is the error of a process that ended with a status, like *exec.ExitError.
type exited int

func (e exited) Error() string { return fmt.Sprintf("exit status %d", int(e)) }
func (e exited) ExitCode() int { return int(e) }

// demoChild runs the commands hoist demo starts in this process. person
// answers their questions with yes, as on a terminal without the TUI.
func demoChild(t *testing.T, person bool, each func(args []string, dir, out string, code int)) {
	t.Helper()
	rt := testRuntime(t)
	setenv(t, "VISUAL", appendLine("# edited").visual(t))
	rt.Attached = func(c *exec.Cmd) error {
		child := *rt
		var out bytes.Buffer
		child.Stdout, child.Stderr, child.Dir = &out, &out, c.Dir
		session := ""
		for _, kv := range c.Env {
			if v, ok := strings.CutPrefix(kv, demo.EnvVar+"="); ok {
				session = v
			}
		}
		env := rt.LookupEnv
		child.LookupEnv = func(k string) (string, bool) {
			if k == demo.EnvVar {
				return session, true
			}
			return env(k)
		}
		if person {
			child.StdinTTY, child.StdoutTTY = true, true
			child.YesNo = func(string, bool) (bool, error) { return true, nil }
			child.Line = func(string) (string, error) { return "u", nil }
		}
		cl, root := newCLI(&child)
		args := c.Args[1:]
		if person {
			args = append([]string{"--plain"}, args...)
		}
		root.SetArgs(args)
		code := 0
		if err := root.Execute(); err != nil {
			code = cl.exit(err)
		}
		each(c.Args[1:], c.Dir, out.String(), code)
		if code != 0 {
			return exited(code)
		}
		return nil
	}
}

// menuPicker is an Interactor that chooses from menus as pick says.
type menuPicker struct {
	app.Nobody
	pick func(m app.Menu) (int, error)
}

func (p menuPicker) Choose(_ context.Context, m app.Menu) (int, error) { return p.pick(m) }

// runDemo is hoist demo on a terminal, with pick as the person at the menus.
func runDemo(t *testing.T, o demo.Options, pick func(m app.Menu) (int, error)) (string, error) {
	t.Helper()
	rt := testRuntime(t)
	var out bytes.Buffer
	prev := *rt
	prev.Stdout, prev.Stderr = &out, &out
	c, _ := newCLI(&prev)
	a := c.human()
	a.Interactive, a.Ask = true, menuPicker{pick: pick}
	o.Fast = true
	err := demo.Run(a, o)
	if es, _ := filepath.Glob(filepath.Join(rt.TempDir, "hoist-demo-*")); len(es) > 0 {
		t.Errorf("left behind: %v", es)
	}
	return out.String(), err
}

// row finds a menu row by its command or text.
func row(t *testing.T, m app.Menu, want string) int {
	t.Helper()
	for i, r := range m.Rows {
		if r.Command == want || r.Text == want {
			return i
		}
	}
	t.Errorf("no %q in the menu %+v", want, m.Rows)
	return -1
}

// empty is what hoist says when a command has nothing to show.
var empty = regexp.MustCompile(`(?i)nothing to |no leftover|no deploy lock|no (complete )?snapshot|no backup|already links|not found|not on the server`)

// personal turns the arguments of a step into ones that need no TUI.
func personal(args []string) []string {
	switch args[0] {
	case "browse":
		return []string{"ls"}
	case "init":
		return append(slices.Clone(args), "--remote-root", "/acme-shop")
	}
	return args
}

// Every step has something to show in its project, and after the first one so
// has every command the menus offer, with the project's state kept in between. status is
// the one that may say there is nothing left to do.
func TestDemoEveryStepHasSomethingToShow(t *testing.T) {
	t.Parallel()
	// Statuses other than 0 are part of the demo.
	codes := map[string]int{
		"drift: push": exitDrift, "drift-conflict: pull": exitDrift, "drift-conflict: push": exitDrift, "edited: verify --extra": exitDrift,
		"exposed: doctor": exitDrift, "locked: push": exitFailure, "shop: verify --extra": exitDrift,
		"release-fail-before: push": exitFailure, "release-fail-after: push": exitInconsistent,
	}
	for _, sc := range demo.Scenarios() {
		for i, st := range sc.Steps {
			t.Run(sc.Name+"/"+strings.Join(st.Args, " "), func(t *testing.T) {
				t.Parallel()
				var ran []string
				first, most := true, 1
				if i == 0 {
					most = 6 // and on through what the menus offer
				}
				demoChild(t, true, func(args []string, _, out string, code int) {
					line := strings.Join(args, " ")
					if first {
						if code != codes[sc.Name+": "+line] {
							t.Errorf("hoist %s: code %d\n%s", line, code, out)
						}
						first = false
					}
					if (code == exitUsage || empty.MatchString(out)) && !(args[0] == "status" && len(ran) > 1) {
						t.Errorf("after %v: hoist %s has nothing to show (code %d):\n%s", ran, line, code, out)
					}
				})
				rt := testRuntime(t)
				attached := rt.Attached
				rt.Attached = func(c *exec.Cmd) error {
					c.Args = append(c.Args[:1:1], personal(c.Args[1:])...)
					return attached(c)
				}
				out, err := runDemo(t, demo.Options{Scenario: sc.Name}, func(m app.Menu) (int, error) {
					if len(ran) == 0 {
						if n := len(m.Rows) - 3; i >= n { // shop has more steps than the menu shows
							first, ran = false, append(ran, "skipped")
							return row(t, m, "Leave"), nil
						}
						ran = append(ran, st.Line())
						return i, nil
					}
					for j, r := range m.Rows {
						if r.Command != "" && !slices.Contains(ran, r.Command) && len(ran) < most {
							ran = append(ran, r.Command)
							return j, nil
						}
					}
					return row(t, m, "Leave"), nil
				})
				if err != nil || first {
					t.Errorf("%v\n%s", err, out)
				}
			})
		}
	}
}

// hoist demo: choose, run, go on in the same project, back to the list, leave.
func TestDemoMenuFlow(t *testing.T) {
	t.Parallel()
	dirs := map[string]bool{}
	var outputs []string
	demoChild(t, true, func(args []string, dir, out string, code int) {
		dirs[dir] = true
		outputs = append(outputs, out)
		if code != 0 {
			t.Errorf("%v: code %d\n%s", args, code, out)
		}
	})
	answers := []string{"Push a few changes", "hoist status", "hoist rollback", "Back to the list", "Undo the last push", "esc", "esc"}
	out, err := runDemo(t, demo.Options{}, func(m app.Menu) (int, error) {
		if len(answers) == 0 {
			t.Fatal("asked again")
		}
		a := answers[0]
		answers = answers[1:]
		switch a {
		case "Undo the last push":
			if m.Rows[m.Start].Text != "Push a few changes" {
				t.Errorf("the list starts on %q, not on what ran last", m.Rows[m.Start].Text)
			}
		case "hoist status":
			if m.Rows[0].Command != a || m.Title != "What next?" {
				t.Errorf("after a push: %+v", m)
			}
		case "esc":
			return -1, nil
		}
		return row(t, m, a), nil
	})
	if err != nil || len(answers) != 0 {
		t.Fatalf("%v, not asked: %v\n%s", err, answers, out)
	}
	if len(outputs) != 4 || len(dirs) != 2 {
		t.Fatalf("%d commands in %d projects\n%s", len(outputs), len(dirs), out)
	}
	if !strings.Contains(outputs[1], "by you") || !strings.Contains(outputs[1], "Nothing to hoist") {
		t.Errorf("status after the push does not see it:\n%s", outputs[1])
	}
	for _, want := range []string{"$ hoist push", "$ hoist status", "$ hoist rollback", "Left the demo and removed its folder"} {
		if !strings.Contains(out, want) {
			t.Errorf("output misses %q:\n%s", want, out)
		}
	}
}

// After a conflict the menu offers the ways out, and they work.
func TestDemoMenuAfterAConflict(t *testing.T) {
	t.Parallel()
	for side, push := range map[string]string{"hoist pull --theirs": "Push your other files", "hoist pull --ours": "Push your version over the server's"} {
		var codes []int
		var last string
		demoChild(t, true, func(_ []string, _, out string, code int) { codes, last = append(codes, code), out })
		asked := 0
		out, err := runDemo(t, demo.Options{Scenario: "drift-conflict", Args: []string{"pull"}}, func(m app.Menu) (int, error) {
			asked++
			switch asked {
			case 1:
				row(t, m, "Take the server's version")
				row(t, m, "Keep your version")
				row(t, m, "Resolve it in a shell")
				return row(t, m, side), nil
			case 2:
				return row(t, m, push), nil
			}
			return row(t, m, "Leave"), nil
		})
		if err != nil || !slices.Equal(codes, []int{exitDrift, 0, 0}) || !strings.Contains(out, "exit code 3: a file has to be resolved first") || !strings.Contains(last, "deploy marker updated") {
			t.Errorf("%s: %v, codes %v\n%s\n%s", side, err, codes, out, last)
		}
	}
}

// A command that fails is part of the demo: its exit code in one line, then
// the menu, which offers it again.
func TestDemoGoesOnAfterAFailure(t *testing.T) {
	t.Parallel()
	var codes []int
	demoChild(t, true, func(_ []string, _, _ string, code int) { codes = append(codes, code) })
	asked := 0
	out, err := runDemo(t, demo.Options{Scenario: "release-fail-before", Args: []string{"push"}}, func(m app.Menu) (int, error) {
		asked++
		if asked == 1 {
			if m.Rows[0].Text != "Run it again" || m.Rows[0].Command != "hoist push" {
				t.Errorf("after the failure: %+v", m.Rows)
			}
			return 0, nil
		}
		return row(t, m, "Leave"), nil
	})
	if err != nil || !slices.Equal(codes, []int{exitFailure, 0}) || !strings.Contains(out, "exit code 1: ") {
		t.Errorf("%v, codes %v\n%s", err, codes, out)
	}
}

// ctrl+c in a menu leaves the demo with 130; a hangup in a command or menu
// ends it without another question. Nothing stays behind (runDemo checks).
func TestDemoLeaves(t *testing.T) {
	t.Parallel()
	demoChild(t, true, func([]string, string, string, int) {})
	if _, err := runDemo(t, demo.Options{Args: []string{"push"}}, func(app.Menu) (int, error) { return -1, app.ErrCancelled }); exitCodeOf(err) != exitAbort || app.Aborted(err) {
		t.Errorf("ctrl+c: %v", err)
	}
	hup, hang := context.WithCancel(context.Background())
	rt := testRuntime(t)
	attached := rt.Attached
	rt.Attached = func(c *exec.Cmd) error { hang(); return attached(c) }
	out, err := runDemo(t, demo.Options{Args: []string{"push"}, Hangup: hup}, func(app.Menu) (int, error) {
		t.Error("asked after a hangup")
		return -1, nil
	})
	if exitCodeOf(err) != exitAbort {
		t.Errorf("hangup: %v\n%s", err, out)
	}
	stop := func() (context.Context, context.CancelFunc) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		return ctx, cancel
	}
	if _, err := runDemo(t, demo.Options{Args: []string{"push"}, Interrupt: stop}, nil); !app.Aborted(err) {
		t.Errorf("ctrl+c during the setup: %v", err)
	}
}

// The shell from a menu returns to it; the list's shell returns to the list.
func TestDemoShellFromTheMenus(t *testing.T) {
	t.Parallel()
	demoChild(t, true, func([]string, string, string, int) {})
	rt := testRuntime(t)
	attached := rt.Attached
	var shells, commands []string
	rt.Attached = func(c *exec.Cmd) error {
		if len(c.Args) > 1 && c.Args[1] == "push" {
			commands = append(commands, c.Dir)
			return attached(c)
		}
		shells = append(shells, c.Dir)
		return nil
	}
	answers := []string{"Open a shell in the sample project", "Push a few changes", "Open a shell here", "Leave"}
	out, err := runDemo(t, demo.Options{NoRC: true}, func(m app.Menu) (int, error) {
		a := answers[0]
		answers = answers[1:]
		return row(t, m, a), nil
	})
	if err != nil || len(shells) != 2 || len(commands) != 1 || shells[1] != commands[0] || shells[0] == commands[0] {
		t.Errorf("%v, shells %v, commands %v\n%s", err, shells, commands, out)
	}
}

// Every command of hoist works with hoist demo or says why not.
func TestDemoKnowsEveryCommand(t *testing.T) {
	t.Parallel()
	outside := []string{"demo", "version", "update", "completion", "help"}
	for _, c := range newRootCmd(testRuntime(t)).Commands() {
		if _, _, ok := demo.For(c.Name(), nil); ok == slices.Contains(outside, c.Name()) {
			t.Errorf("hoist demo %s: has a project: %v", c.Name(), ok)
		}
	}
	for _, e := range demo.Entries() {
		if sc, ok := demo.Find(e.Scenario); !ok || !slices.ContainsFunc(sc.Steps, func(s demo.Step) bool { return s.Title == e.Title }) {
			t.Errorf("menu entry %q is no step of %s", e.Title, e.Scenario)
		}
	}
	for line, want := range map[string]string{"push": "push", "push delete": "mass-delete", "push uncommitted": "shop", "push all": "push",
		"clean": "leftovers", "clean ignored": "long", "rollback": "rollback", "verify": "edited", "pull": "drift", "task": "release", "status json": "push"} {
		f := strings.Fields(line)
		if sc, _, _ := demo.For(f[0], f[1:]); sc.Name != want {
			t.Errorf("%s runs in %s, want %s", line, sc.Name, want)
		}
	}
}

// Without a terminal hoist demo asks nothing: a list, or the command with
// its output alone and its exit status.
func TestDemoWithoutATerminal(t *testing.T) {
	t.Parallel()
	rt := testRuntime(t)
	var last string
	demoChild(t, false, func(args []string, _, out string, _ int) { last = strings.Join(args, " ") + "\n" + out })
	cwd := t.TempDir()
	out, errOut, code := run(t, cwd, "demo")
	for _, want := range []string{"hoist demo push\n", "hoist demo clean --ignored\n", "hoist demo --scenario drift push\n", "hoist demo shell"} {
		if code != 0 || !strings.Contains(out, want) {
			t.Errorf("the list misses %q: code %d\n%s%s", want, code, out, errOut)
		}
	}
	// Each line of the list starts what it says.
	temp := rt.TempDir
	rt.TempDir = filepath.Join(temp, "missing") // the setup fails, so only the checks run
	for _, l := range regexp.MustCompile(`(?m)  hoist (demo .*)$`).FindAllStringSubmatch(out, -1) {
		if _, errOut, code := run(t, cwd, strings.Fields(l[1])...); code != exitFailure {
			t.Errorf("%s: code %d %s", l[1], code, errOut)
		}
	}
	rt.TempDir = temp
	for _, c := range []struct {
		args  string
		code  int
		child string
	}{
		{"push --plan", 0, "push --plan\n"},
		{"push", exitUsage, "refusing to run hoist push on a LIVE target"},
		{"doctor", exitDrift, "anyone can download it"},
		{"get", exitUsage, "get media/2026\n"},
		{"--scenario drift push --plan", exitDrift, "templates/footer.php  changed on the server"},
		{"status --json", 0, `"marker_checked": true`},
	} {
		out, errOut, code := run(t, cwd, append([]string{"demo", "--fast"}, strings.Fields(c.args)...)...)
		if code != c.code || !strings.Contains(last, c.child) || out != "" {
			t.Errorf("%s: code %d, stdout %q, stderr %q, command:\n%s", c.args, code, out, errOut, last)
		}
	}
	if _, _, code := run(t, cwd, "--plain", "demo", "--fast", "status"); code != 0 || !strings.HasPrefix(last, "--plain=true status\n") {
		t.Errorf("global flags: code %d, %s", code, last)
	}
	if es, _ := os.ReadDir(rt.TempDir); len(es) > 0 {
		t.Errorf("left behind: %v", es)
	}
}

// Words that are no command are refused before a project is set up.
func TestDemoRefusesOtherWords(t *testing.T) {
	t.Parallel()
	rt := testRuntime(t)
	rt.Attached = func(c *exec.Cmd) error { t.Errorf("started %v", c.Args); return nil }
	for args, want := range map[string]string{
		"nope":               `hoist has no command "nope"`,
		"long":               "long is a sample project, not a command: hoist demo --scenario long",
		"update":             "run hoist update itself",
		"demo":               "run hoist demo itself",
		"push --nope":        "unknown flag: --nope",
		"push --keep":        "belongs before the command: hoist demo --keep push",
		"shell now":          "takes no arguments",
		"ls a b":             "accepts at most 1 arg",
		"--scenario x push":  `unknown demo scenario "x"`,
		"--scenario x shell": `unknown demo scenario "x"`,
	} {
		if out, errOut, code := run(t, t.TempDir(), append([]string{"demo"}, strings.Fields(args)...)...); code != exitUsage || !strings.Contains(errOut, want) {
			t.Errorf("demo %s: code %d\n%s%s", args, code, out, errOut)
		}
	}
	if out, _, code := run(t, t.TempDir(), "demo", "push", "--help"); code != 0 || !strings.Contains(out, "hoist push [paths...]") {
		t.Errorf("demo push --help: code %d\n%s", code, out)
	}
}

// In a demo shell hoist demo lists what to try in its project.
func TestDemoInsideADemo(t *testing.T) {
	t.Parallel()
	s := demoSession(t, "long")
	out, errOut, code := run(t, s.Project(), "demo")
	if code != 0 || !strings.Contains(out, "hoist clean --ignored  Remove ignored files from the server") || !strings.Contains(out, "exit leaves this shell") {
		t.Errorf("code %d\n%s%s", code, out, errOut)
	}
	for _, args := range [][]string{{"demo", "push"}, {"demo", "shell"}, {"demo", "--scenario", "drift"}} {
		if _, errOut, code := run(t, s.Project(), args...); code != exitUsage || !strings.Contains(errOut, "already inside a hoist demo") {
			t.Errorf("%v: code %d %s", args, code, errOut)
		}
	}
	setenv(t, demo.EnvVar, t.TempDir())
	if _, errOut, code := run(t, t.TempDir(), "demo"); code != exitUsage || !strings.Contains(errOut, "is not a hoist demo") {
		t.Errorf("broken session: code %d %s", code, errOut)
	}
}
