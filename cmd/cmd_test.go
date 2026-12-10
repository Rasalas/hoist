package cmd

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rasalas/hoist/internal/term"
	"github.com/spf13/pflag"
)

// fakeTTY makes run look like a terminal session (for hoist edit).
var fakeTTY bool

// run executes hoist with args in dir, as a non-interactive process would.
func run(t *testing.T, dir string, args ...string) (stdout, stderr string, code int) {
	t.Helper()
	wd, _ := os.Getwd()
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}
	defer os.Chdir(wd)

	var out, errb bytes.Buffer
	term.W, term.E = &out, &errb
	defer func() { term.W, term.E = os.Stdout, os.Stderr }()
	flags = struct {
		target string
		config string
		plain  bool
	}{}
	planFlags.since, planFlags.sinceDate, planFlags.uncommitted, planFlags.all = "", "", false, false
	pushFlags.delete, pushFlags.dryRun, pushFlags.yes, pushFlags.confirmHost, pushFlags.trustHost = false, false, false, "", false
	pushFlags.force, pushFlags.showDiff, pushFlags.clean, pushFlags.json = false, false, false, false
	pushFlags.withIncludes, pushFlags.fast, pushFlags.plan, pushFlags.apply = false, false, false, ""
	statusFlags.porcelain, statusFlags.offline, statusFlags.json = false, false, false
	rollbackFlags = struct {
		list        bool
		dryRun      bool
		yes         bool
		confirmHost string
		trustHost   bool
		force       bool
		showDiff    bool
		json        bool
		plan        bool
		apply       string
	}{}
	jsonW = nil
	verifyFlags.ref, verifyFlags.extra, verifyFlags.fast, verifyFlags.json = "", false, false, false
	cleanFlags.yes, cleanFlags.dryRun, cleanFlags.plan, cleanFlags.apply = false, false, false, ""
	markFlags.yes, markFlags.force, markFlags.trustHost, markFlags.json, markFlags.plan, markFlags.apply = false, false, false, false, false, ""
	initFlags.fromVSCode, initFlags.force = false, false
	initFlags.host, initFlags.user, initFlags.name, initFlags.protocol = "", "", "production", "sftp"

	editFlags.maxSize, editFlags.yes, editFlags.confirmHost, editFlags.trustHost = defaultMaxEditSize, false, "", false
	backupFlags.to, backupFlags.excludes, backupFlags.full, backupFlags.jobs, backupFlags.archive = "", nil, false, 4, false
	backupFlags.list, backupFlags.prune, backupFlags.keep, backupFlags.json, backupFlags.trustHost = false, false, 0, false, false
	restoreFlags.from, restoreFlags.excludes, restoreFlags.delete, restoreFlags.fast, restoreFlags.dryRun = "", nil, false, false, false
	restoreFlags.yes, restoreFlags.confirmHost, restoreFlags.trustHost, restoreFlags.json = false, "", false, false
	restoreFlags.plan, restoreFlags.apply, restoreArgs = false, "", nil
	initFlags.remoteRoot, initFlags.env, initFlags.password, initFlags.port = "", "", "", 0
	for _, c := range rootCmd.Commands() {
		c.Flags().VisitAll(func(f *pflag.Flag) { f.Changed = false })
	}
	tty := fakeTTY
	isTerminal = func(uintptr) bool { return tty }
	rootCmd.SetArgs(args)
	err := rootCmd.Execute()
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
	dir := project(t, "staging")
	_, errOut, code := run(t, dir, "push")
	if code != exitUsage || !strings.Contains(errOut, "--yes") {
		t.Errorf("code %d, stderr: %s", code, errOut)
	}
}

func TestDryRunNeverConnects(t *testing.T) {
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
	dir := project(t, "staging")
	t.Setenv("HOIST_KNOWN_HOSTS", filepath.Join(t.TempDir(), "kh"))
	_, errOut, code := run(t, dir, "push", "--yes")
	if code != exitFailure || !strings.Contains(errOut, "connect to deploy.example.invalid") {
		t.Errorf("code %d, stderr: %s", code, errOut)
	}
}

func TestInitFromVSCodeDropsPlaintextPassword(t *testing.T) {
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

func TestMissingConfig(t *testing.T) {
	dir := t.TempDir()
	git(t, dir, "init", "-q")
	_, errOut, code := run(t, dir, "status")
	if code != exitUsage || !strings.Contains(errOut, "hoist init") {
		t.Errorf("code %d, stderr: %s", code, errOut)
	}
}

func TestRemoteDir(t *testing.T) {
	cases := []struct {
		root string
		args []string
		want string
	}{
		{"/var/www", nil, "/var/www"},
		{"/var/www", []string{"wp-content"}, "/var/www/wp-content"},
		{"/var/www", []string{"/etc"}, "/etc"},
		{"", nil, "."},
		{"httpdocs", []string{"."}, "httpdocs"},
	}
	for _, c := range cases {
		if got := remoteDir(c.root, c.args); got != c.want {
			t.Errorf("remoteDir(%q, %v) = %q, want %q", c.root, c.args, got, c.want)
		}
	}
}

func TestEnsureGitignoreIsIdempotent(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, ".gitignore", "vendor/\n.hoist/backups/")
	for i := 0; i < 2; i++ {
		if err := ensureGitignore(dir); err != nil {
			t.Fatal(err)
		}
	}
	data, _ := os.ReadFile(filepath.Join(dir, ".gitignore"))
	if got := string(data); strings.Count(got, "config.local.toml") != 1 || strings.Count(got, "backups/\n") != 1 || !strings.HasPrefix(got, "vendor/\n") {
		t.Errorf(".gitignore = %q", got)
	}
}
