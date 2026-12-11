package cmd

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rasalas/hoist/internal/app"
	"github.com/rasalas/hoist/internal/remote"
	"github.com/rasalas/hoist/internal/version"
)

// runtimes holds each test's fake process. Helpers such as fakeServer and
// editEnv adjust it; run builds a fresh command tree from it.
var runtimes sync.Map // *testing.T → *app.Runtime

func testRuntime(t *testing.T) *app.Runtime {
	if rt, ok := runtimes.Load(t); ok {
		return rt.(*app.Runtime)
	}
	noTerminal := errors.New("no terminal in tests")
	env := map[string]string{"HOIST_KNOWN_HOSTS": filepath.Join(t.TempDir(), "known_hosts"), "HOIST_SSH_CONFIG": "none"}
	for _, k := range []string{"HOME", "PATH"} {
		env[k] = os.Getenv(k)
	}
	rt := &app.Runtime{Dial: remote.Dial, Now: time.Now, Version: version.Get().Short(), TempDir: t.TempDir(), CacheDir: t.TempDir(),
		LookupEnv: func(k string) (string, bool) { v, ok := env[k]; return v, ok },
		Line:      func(string) (string, error) { return "", noTerminal },
		YesNo:     func(string, bool) (bool, error) { return false, noTerminal }}
	runtimes.Store(t, rt)
	t.Cleanup(func() { runtimes.Delete(t) })
	return rt
}

// setenv sets a variable in the test's runtime only; the process
// environment stays untouched, so tests run in parallel.
func setenv(t *testing.T, k, v string) {
	rt := testRuntime(t)
	prev := rt.LookupEnv
	rt.LookupEnv = func(key string) (string, bool) {
		if key == k {
			return v, true
		}
		return prev(key)
	}
}

// run executes hoist with args in dir, as a non-interactive process would.
func run(t *testing.T, dir string, args ...string) (stdout, stderr string, code int) {
	t.Helper()
	var out, errb bytes.Buffer
	rt := *testRuntime(t)
	rt.Stdout, rt.Stderr, rt.Dir = &out, &errb, dir
	root := newRootCmd(&rt)
	root.SetArgs(args)
	err := root.Execute()
	code = 0
	if err != nil {
		code = exitCodeOf(err)
		errb.WriteString(err.Error())
	}
	return out.String(), errb.String(), code
}

func git(t *testing.T, dir string, args ...string) {
	t.Helper()
	c := exec.Command("git", args...)
	c.Dir = dir
	c.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.invalid",
		"GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.invalid", "GIT_CONFIG_GLOBAL=/dev/null")
	if out, err := c.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

func write(t *testing.T, dir, name, content string) {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// project creates a repo with one change since origin/main and a target that
// points at a reserved, unresolvable host so nothing can ever connect.
func project(t *testing.T, env string) string {
	t.Helper()
	dir := t.TempDir()
	git(t, dir, "init", "-q", "-b", "main")
	write(t, dir, "index.php", "v1")
	write(t, dir, "old.php", "x")
	git(t, dir, "add", "-A")
	git(t, dir, "commit", "-qm", "base")
	git(t, dir, "update-ref", "refs/remotes/origin/main", "HEAD")
	write(t, dir, "index.php", "v2")
	git(t, dir, "rm", "-q", "old.php")
	git(t, dir, "commit", "-qam", "change")
	cfg := "[targets.web]\nprotocol = \"sftp\"\nhost = \"deploy.example.invalid\"\nuser = \"u\"\nremote_root = \"/www\"\npassword = \"env:HOIST_TEST_NEVER_SET\"\n"
	if env != "" {
		cfg += "env = \"" + env + "\"\n"
	}
	write(t, dir, ".hoist/config.toml", cfg)
	return dir
}

func TestStatusPorcelain(t *testing.T) {
	t.Parallel()
	dir := project(t, "")
	out, errOut, code := run(t, dir, "status", "--porcelain")
	if code != 0 {
		t.Fatalf("code %d: %s", code, errOut)
	}
	if out != "M\tindex.php\nD\told.php\n" {
		t.Errorf("porcelain = %q", out)
	}
}

func TestStatusPlainShowsLiveTargetAndDeletes(t *testing.T) {
	t.Parallel()
	dir := project(t, "")
	out, _, code := run(t, dir, "status")
	if code != 0 {
		t.Fatal(code)
	}
	for _, want := range []string{"[LIVE]", "sftp://u@deploy.example.invalid:22/www", "~ index.php", "- old.php", "stays on the server unless deletes are armed", "1 commit"} {
		if !strings.Contains(out, want) {
			t.Errorf("status output missing %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "\x1b[") {
		t.Error("non-TTY output must not contain escape codes")
	}
}

func TestPushRefusesLiveWithoutTerminal(t *testing.T) {
	t.Parallel()
	dir := project(t, "")
	_, errOut, code := run(t, dir, "push")
	if code != exitUsage || !strings.Contains(errOut, "hoist push --plan") || !strings.Contains(errOut, "hoist push --apply <plan id>") {
		t.Errorf("code %d, stderr:\n%s", code, errOut)
	}
	_, errOut, code = run(t, dir, "push", "--yes")
	if code != exitUsage || !strings.Contains(errOut, "--yes only confirms staging and dev") {
		t.Errorf("--yes on LIVE: code %d, stderr:\n%s", code, errOut)
	}
	for _, c := range []string{"push", "rollback", "restore", "edit"} {
		_, errOut, code = run(t, dir, c, "--confirm-host", "deploy.example.invalid")
		if code != exitUsage || !strings.Contains(errOut, "--confirm-host was removed") {
			t.Errorf("%s --confirm-host: code %d, stderr:\n%s", c, code, errOut)
		}
	}
}

func TestPushStagingNeedsYes(t *testing.T) {
	t.Parallel()
	dir := project(t, "staging")
	_, errOut, code := run(t, dir, "push")
	if code != exitUsage || !strings.Contains(errOut, "--yes") {
		t.Errorf("code %d, stderr: %s", code, errOut)
	}
}

func TestDryRunNeverConnects(t *testing.T) {
	t.Parallel()
	dir := project(t, "")
	out, errOut, code := run(t, dir, "push", "--dry-run", "--delete")
	if code != 0 {
		t.Fatalf("code %d: %s", code, errOut)
	}
	if !strings.Contains(out, "Dry run: nothing was uploaded or deleted.") || !strings.Contains(out, "- old.php") || strings.Contains(out, "stays on the server") {
		t.Errorf("dry run output:\n%s", out)
	}
}

func TestConfirmedPushFailsToConnectWithExitOne(t *testing.T) {
	t.Parallel()
	dir := project(t, "staging")
	_, errOut, code := run(t, dir, "push", "--yes")
	if code != exitFailure || !strings.Contains(errOut, "connect to deploy.example.invalid") {
		t.Errorf("code %d, stderr: %s", code, errOut)
	}
}

func TestInitFromVSCodeDropsPlaintextPassword(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	write(t, dir, ".vscode/sftp.json", `{"name": "Shop", "host": "h.example.invalid", "protocol": "ftp", "username": "u",
		"password": "very-secret", "remotePath": "/httpdocs", "uploadOnSave": true}`)
	out, errOut, code := run(t, dir, "init", "--from-vscode")
	if code != 0 {
		t.Fatalf("code %d: %s", code, errOut)
	}
	data, err := os.ReadFile(filepath.Join(dir, ".hoist", "config.toml"))
	if err != nil {
		t.Fatal(err)
	}
	gi, err := os.ReadFile(filepath.Join(dir, ".gitignore"))
	if err != nil || !strings.Contains(string(gi), "/.hoist/config.local.toml\n") || !strings.Contains(string(gi), "/.hoist/backups/\n") {
		t.Fatalf(".gitignore = %q, %v", gi, err)
	}
	if err != nil {
		t.Fatal(err)
	}
	s := string(data)
	if strings.Contains(s, "very-secret") || strings.Contains(out+errOut, "very-secret") {
		t.Fatal("plaintext password leaked")
	}
	if !strings.Contains(s, `password = "keychain:hoist/u@h.example.invalid"`) || !strings.Contains(s, "[targets.shop]") {
		t.Errorf("config.toml:\n%s", s)
	}
	if _, _, code := run(t, dir, "init", "--from-vscode"); code != exitUsage {
		t.Errorf("second init without --force: code %d", code)
	}
}

func TestInitTemplateIsIncompleteOnPurpose(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	if _, errOut, code := run(t, dir, "init"); code != 0 {
		t.Fatalf("code %d: %s", code, errOut)
	}
	// An unfilled template must not load, so nothing can connect to a placeholder.
	_, errOut, code := run(t, dir, "status")
	if code != exitUsage || !strings.Contains(errOut, "host is required") {
		t.Errorf("code %d, stderr: %s", code, errOut)
	}
}

func TestCancelledInitLeavesNoHoistFolder(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	rt := testRuntime(t)
	rt.StdinTTY, rt.StdoutTTY = true, true
	rt.Line = func(string) (string, error) { return "", app.ErrCancelled }
	if _, errOut, code := run(t, dir, "init"); code != exitAbort {
		t.Fatalf("code %d: %s", code, errOut)
	}
	if _, err := os.Stat(filepath.Join(dir, ".hoist")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf(".hoist after a cancelled init: %v", err)
	}
}

func TestMissingConfig(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	git(t, dir, "init", "-q")
	_, errOut, code := run(t, dir, "status")
	if code != exitUsage || !strings.Contains(errOut, "hoist init") {
		t.Errorf("code %d, stderr: %s", code, errOut)
	}
}

func TestVersion(t *testing.T) {
	t.Parallel()
	for _, args := range [][]string{{"version"}, {"--version"}} {
		out, _, code := run(t, t.TempDir(), args...)
		if code != 0 || !strings.HasPrefix(out, "hoist "+version.Get().Version+"\n") || !strings.Contains(out, "\ngo      go") {
			t.Errorf("%v: code %d\n%s", args, code, out)
		}
	}
}
