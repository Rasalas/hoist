package cmd

import (
	"context"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/rasalas/hoist/internal/demo"
)

// demoSession sets up a scenario (fast) in a folder of its own and points
// the test's runtime at it, as the demo's shell does.
func demoSession(t *testing.T, name string) *demo.Session {
	t.Helper()
	sc, ok := demo.Find(name)
	if !ok {
		t.Fatalf("no scenario %s", name)
	}
	s, err := demo.Setup(context.Background(), testRuntime(t), t.TempDir(), sc, true)
	if err != nil {
		t.Fatal(err)
	}
	setenv(t, demo.EnvVar, s.Dir)
	return s
}

var planIDRE = regexp.MustCompile(`hoist (?:push|rollback) --apply ([0-9a-f]{8})`)

// planAndApply saves a plan and applies it, as on a LIVE target without a terminal.
func planAndApply(t *testing.T, dir string, args ...string) (string, int) {
	t.Helper()
	out, errOut, code := run(t, dir, append(args, "--plan")...)
	m := planIDRE.FindStringSubmatch(out)
	if code != 0 || m == nil {
		t.Fatalf("%v --plan: code %d\n%s\n%s", args, code, out, errOut)
	}
	out, errOut, code = run(t, dir, args[0], "--apply", m[1])
	return out + errOut, code
}

func TestDemoListsScenarios(t *testing.T) {
	t.Parallel()
	out, errOut, code := run(t, t.TempDir(), "demo")
	if code != 0 {
		t.Fatalf("code %d: %s", code, errOut)
	}
	for _, sc := range demo.Scenarios() {
		if !strings.Contains(out, "  "+sc.Name+"  ") {
			t.Errorf("list misses %s:\n%s", sc.Name, out)
		}
	}
	if _, errOut, code := run(t, t.TempDir(), "demo", "nope"); code != exitUsage || !strings.Contains(errOut, "unknown demo scenario") {
		t.Errorf("unknown scenario: code %d, %s", code, errOut)
	}
}

// Each scenario's first command reaches its screen, driven without a terminal.
func TestDemoScenariosReachTheirFirstScreen(t *testing.T) {
	t.Parallel()
	plan := func(want ...string) func(t *testing.T, dir string) {
		return func(t *testing.T, dir string) {
			out, errOut, code := run(t, dir, "push", "--plan")
			if code != 0 {
				t.Fatalf("code %d\n%s\n%s", code, out, errOut)
			}
			for _, w := range want {
				if !strings.Contains(out, w) {
					t.Errorf("plan misses %q:\n%s", w, out)
				}
			}
		}
	}
	release := func(code int, want ...string) func(t *testing.T, dir string) {
		return func(t *testing.T, dir string) {
			out, got := planAndApply(t, dir, "push")
			if got != code {
				t.Fatalf("code %d, want %d\n%s", got, code, out)
			}
			for _, w := range want {
				if !strings.Contains(out, w) {
					t.Errorf("output misses %q:\n%s", w, out)
				}
			}
		}
	}
	cases := map[string]func(t *testing.T, dir string){
		"push": plan("[LIVE]  demo  sftp://demo@demo.invalid:22/var/www/acme-shop", "demo server, simulated on this machine",
			"+ src/Billing/InvoiceExport.php", "~ vendor/acme/pay/src/Client.php", "- assets/js/legacy-checkout.js"),
		"long": func(t *testing.T, dir string) {
			plan("271 files", "assets/icons/duotone/  80 files")(t, dir)
			out, errOut, code := run(t, dir, "clean", "--ignored", "--plan")
			if code != 0 || !strings.Contains(out, "docker/  8 files") || !strings.Contains(out, "docs/  17 files") ||
				!strings.Contains(out, "1 file is no longer in git") {
				t.Errorf("clean --ignored: code %d\n%s\n%s", code, out, errOut)
			}
		},
		"drift": func(t *testing.T, dir string) {
			out, errOut, code := run(t, dir, "push", "--plan")
			if code != exitDrift || !strings.Contains(out+errOut, "templates/footer.php  changed on the server since the base") {
				t.Fatalf("code %d\n%s\n%s", code, out, errOut)
			}
			// p in the review runs this pull for the file: it merges cleanly.
			out, errOut, code = run(t, dir, "pull", "templates/footer.php")
			footer, _ := os.ReadFile(filepath.Join(dir, "templates", "footer.php"))
			if code != 0 || !strings.Contains(string(footer), "© 2026") || !strings.Contains(string(footer), "9–18") {
				t.Errorf("pull: code %d\n%s\n%s\n%s", code, out, errOut, footer)
			}
		},
		"drift-conflict": func(t *testing.T, dir string) {
			out, errOut, code := run(t, dir, "pull", "templates/footer.php")
			footer, _ := os.ReadFile(filepath.Join(dir, "templates", "footer.php"))
			if code != exitDrift || !strings.Contains(string(footer), "<<<<<<< local") {
				t.Errorf("pull: code %d\n%s\n%s\n%s", code, out, errOut, footer)
			}
		},
		"risky": plan("! risky: matches *.sql", "4 risky files left out on LIVE"),
		"mass-delete": func(t *testing.T, dir string) {
			out, errOut, code := run(t, dir, "push", "--delete", "--plan")
			if code != exitUsage || !strings.Contains(out+errOut, "refusing to delete 84 files") {
				t.Errorf("code %d\n%s\n%s", code, out, errOut)
			}
		},
		"overlay":             plan("templates/header.php (was uncommitted)", "- debug.php", "uploaded uncommitted, not in git"),
		"release":             release(0, "composer:install", "laravel:migrate", "laravel:queue:restart", "is live"),
		"release-fail-before": release(exitFailure, "Duplicate column name", "the live release was not touched"),
		"release-fail-after":  release(exitInconsistent, "Connection refused", "is live, but laravel:queue:restart failed"),
		"rollback": func(t *testing.T, dir string) {
			out, code := planAndApply(t, dir, "rollback")
			if code != 0 || !strings.Contains(out, "legacy-checkout.js") {
				t.Errorf("code %d\n%s", code, out)
			}
		},
		"init": func(t *testing.T, dir string) {
			out, errOut, code := run(t, dir, "init", "--host", "demo.invalid", "--user", "demo", "--name", "demo", "--remote-root", "/acme-shop")
			if code != 0 {
				t.Fatalf("init: code %d\n%s\n%s", code, out, errOut)
			}
			out, errOut, code = run(t, dir, "ls", "/")
			if code != 0 || !strings.Contains(out, "public_html/") || !strings.Contains(out, "acme-shop/") {
				t.Errorf("ls /: code %d\n%s\n%s", code, out, errOut)
			}
			out, errOut, code = run(t, dir, "push", "--all", "--plan")
			if code != 0 || !strings.Contains(out, "Plan  all files") || !strings.Contains(out, "+ templates/header.php") {
				t.Errorf("push --all: code %d\n%s\n%s", code, out, errOut)
			}
		},
		"browse": func(t *testing.T, dir string) {
			out, errOut, code := run(t, dir, "ls", "media/2026/12")
			if code != 0 || !strings.Contains(out, "advent-blend.jpg") {
				t.Errorf("ls: code %d\n%s\n%s", code, out, errOut)
			}
		},
	}
	for _, sc := range demo.Scenarios() {
		check, ok := cases[sc.Name]
		if !ok {
			t.Errorf("scenario %s has no test", sc.Name)
			continue
		}
		t.Run(sc.Name, func(t *testing.T) {
			t.Parallel()
			s := demoSession(t, sc.Name)
			check(t, s.Project())
		})
	}
}

// The server keeps its state between commands of one session.
func TestDemoSessionKeepsTheServerBetweenCommands(t *testing.T) {
	t.Parallel()
	s := demoSession(t, "push")
	dir := s.Project()
	if out, code := planAndApply(t, dir, "push", "--delete"); code != 0 {
		t.Fatalf("push: code %d\n%s", code, out)
	}
	srv := s.Server()
	if _, ok := srv.Get("/var/www/acme-shop/assets/js/legacy-checkout.js"); ok {
		t.Error("the push should have deleted legacy-checkout.js")
	}
	out, _, code := run(t, dir, "status")
	if code != 0 || !strings.Contains(out, "Nothing to hoist") {
		t.Errorf("status after the push: code %d\n%s", code, out)
	}
	if out, code := planAndApply(t, dir, "rollback"); code != 0 {
		t.Fatalf("rollback: code %d\n%s", code, out)
	}
	if _, ok := srv.Get("/var/www/acme-shop/assets/js/legacy-checkout.js"); !ok {
		t.Error("the rollback should have restored legacy-checkout.js")
	}
}

func TestDemoRefusesOtherTargetsAndFolders(t *testing.T) {
	t.Parallel()
	s := demoSession(t, "push")
	dir := s.Project()
	cfg := filepath.Join(dir, ".hoist", "config.toml")
	b, _ := os.ReadFile(cfg)
	other := "\n[targets.real]\nprotocol = \"sftp\"\nhost = \"deploy.example.invalid\"\nuser = \"u\"\nremote_root = \"/www\"\n"
	write(t, dir, ".hoist/config.toml", string(b)+other)
	_, errOut, code := run(t, dir, "-t", "real", "push", "--plan")
	if code != exitFailure || !strings.Contains(errOut, "only connects to its simulated server demo.invalid, never to deploy.example.invalid") {
		t.Errorf("other target: code %d\n%s", code, errOut)
	}
	// A project outside the demo, and a config from elsewhere, are refused before anything runs.
	outside := project(t, "staging")
	for _, args := range [][]string{{"status"}, {"push", "--yes"}, {"init", "--force", "--host", "demo.invalid", "--user", "demo"}} {
		if _, errOut, code := run(t, outside, args...); code != exitUsage || !strings.Contains(errOut, "this shell is a hoist demo") {
			t.Errorf("%v outside the demo: code %d\n%s", args, code, errOut)
		}
	}
	if _, errOut, code := run(t, dir, "-c", filepath.Join(outside, ".hoist", "config.toml"), "status"); code != exitUsage || !strings.Contains(errOut, "this shell is a hoist demo") {
		t.Errorf("-c outside the demo: code %d\n%s", code, errOut)
	}
	if _, errOut, code := run(t, dir, "demo", "push"); code != exitUsage || !strings.Contains(errOut, "already inside a hoist demo") {
		t.Errorf("nested demo: code %d\n%s", code, errOut)
	}
}

func TestDemoBrokenSessionRefusesEverything(t *testing.T) {
	t.Parallel()
	dir := project(t, "staging")
	setenv(t, demo.EnvVar, t.TempDir())
	if _, errOut, code := run(t, dir, "push", "--yes"); code != exitUsage || !strings.Contains(errOut, "is not a hoist demo") {
		t.Errorf("code %d\n%s", code, errOut)
	}
}

// A session writes below its own folder only: not in the runtime's temp
// and cache folders, and not in HOME.
func TestDemoWritesOnlyInsideItsFolder(t *testing.T) {
	t.Parallel()
	rt := testRuntime(t)
	home := t.TempDir()
	setenv(t, "HOME", home)
	parent := t.TempDir()
	for _, name := range []string{"push", "release"} {
		sc, _ := demo.Find(name)
		s, err := demo.Setup(context.Background(), rt, parent, sc, true)
		if err != nil {
			t.Fatal(err)
		}
		setenv(t, demo.EnvVar, s.Dir)
		if out, code := planAndApply(t, s.Project(), "push"); code != 0 {
			t.Fatalf("%s: code %d\n%s", name, code, out)
		}
	}
	for _, d := range []string{home, rt.TempDir, rt.CacheDir} {
		if es, _ := os.ReadDir(d); len(es) > 0 {
			t.Errorf("%s holds %v", d, es)
		}
	}
	if es, _ := os.ReadDir(parent); len(es) != 2 {
		t.Errorf("parent holds %v, want the two session folders", es)
	}
}

// hoist demo starts a shell in the project and removes the folder when it ends.
func TestDemoShellAndCleanup(t *testing.T) {
	t.Parallel()
	rt := testRuntime(t)
	var shellDir, session string
	rt.Attached = func(c *exec.Cmd) error {
		shellDir = c.Dir
		for _, kv := range c.Env {
			if v, ok := strings.CutPrefix(kv, demo.EnvVar+"="); ok {
				session = v
			}
		}
		// What the person types in the shell: a command in the project.
		if _, err := os.Stat(filepath.Join(session, "server", "var", "www", "acme-shop", ".hoist", "deployed.json")); err != nil {
			t.Errorf("the server has no marker: %v", err)
		}
		return nil
	}
	out, errOut, code := run(t, t.TempDir(), "demo", "push", "--fast")
	if code != 0 {
		t.Fatalf("code %d\n%s\n%s", code, out, errOut)
	}
	if session == "" || shellDir != filepath.Join(session, "acme-shop") {
		t.Fatalf("shell in %q, session %q", shellDir, session)
	}
	if _, err := os.Stat(session); !os.IsNotExist(err) {
		t.Errorf("the demo folder should be gone: %v", err)
	}
	if !strings.Contains(out, "try  hoist push") || !strings.Contains(out, "removed its folder") {
		t.Errorf("output:\n%s", out)
	}

	out, _, code = run(t, t.TempDir(), "demo", "rollback", "--fast", "--keep")
	if code != 0 || !strings.Contains(out, "Kept the demo in "+session) {
		t.Fatalf("code %d\n%s", code, out)
	}
	if _, err := os.Stat(filepath.Join(session, "acme-shop", ".git")); err != nil {
		t.Errorf("--keep should keep the folder: %v", err)
	}
}

// Recordings and screenshots of a demo must not show who made them: the
// person's account, machine and home folder never reach its output.
func TestDemoOutputHidesTheLocalAccount(t *testing.T) {
	t.Parallel()
	var secrets []string
	if u, err := user.Current(); err == nil {
		secrets = append(secrets, u.Username)
	}
	if h, err := os.Hostname(); err == nil {
		secrets = append(secrets, h, strings.Split(h, ".")[0])
	}
	if home, err := os.UserHomeDir(); err == nil && len(home) > 1 {
		secrets = append(secrets, home)
	}
	for _, name := range []string{"drift", "release"} {
		s := demoSession(t, name)
		dir := s.Project()
		var all strings.Builder
		for _, args := range [][]string{{"push"}, {"status"}, {"status", "--json"}} {
			if args[0] == "push" {
				out, _ := planAndApply(t, dir, "push", "--force")
				all.WriteString(out)
				continue
			}
			out, errOut, _ := run(t, dir, args...)
			all.WriteString(out + errOut)
		}
		for _, s := range secrets {
			// Words the demo prints itself cannot tell anything.
			if len(s) < 3 || regexp.MustCompile(`^(alex|demo|you|hoist|main|root|web)$`).MatchString(s) {
				continue
			}
			if regexp.MustCompile(`\b` + regexp.QuoteMeta(s) + `\b`).MatchString(all.String()) {
				t.Errorf("%s: the output shows %q:\n%s", name, s, all.String())
			}
		}
		if !strings.Contains(all.String(), "by you") {
			t.Errorf("%s: the person's deploy should read \"by you\":\n%s", name, all.String())
		}
	}
}

// A fixed clock repeats the sample history to the commit id (make screenshots).
func TestDemoClockRepeatsHistory(t *testing.T) {
	t.Parallel()
	sc, _ := demo.Find("push")
	head := func() string {
		rt := testRuntime(t)
		rt.Now = func() time.Time { return time.Date(2026, 12, 10, 9, 30, 0, 0, time.UTC) }
		s, err := demo.Setup(context.Background(), rt, t.TempDir(), sc, true)
		if err != nil {
			t.Fatal(err)
		}
		out, err := exec.Command("git", "-C", s.Project(), "rev-parse", "HEAD").Output()
		if err != nil {
			t.Fatal(err)
		}
		return strings.TrimSpace(string(out))
	}
	if a, b := head(), head(); a != b {
		t.Fatalf("HEAD differs with the same clock: %s, %s", a, b)
	}
}

func TestDemoGet(t *testing.T) {
	t.Parallel()
	s := demoSession(t, "drift")
	dir := s.Project()
	want, ok := s.Server().Get("/var/www/acme-shop/templates/footer.php")
	if !ok {
		t.Fatal("no footer on the demo server")
	}
	out, errOut, code := run(t, dir, "get", "templates/footer.php", "--yes", "--overwrite")
	if code != 0 {
		t.Fatalf("code %d\n%s\n%s", code, out, errOut)
	}
	if got := readFile(t, dir, "templates/footer.php"); got != want {
		t.Errorf("footer %q, want the server's %q", got, want)
	}
	if _, errOut, code := run(t, t.TempDir(), "get", "x", "--yes"); code != exitUsage || !strings.Contains(errOut, "hoist demo") {
		t.Errorf("outside the demo folder: %d %s", code, errOut)
	}
}
