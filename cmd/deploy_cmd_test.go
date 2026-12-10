package cmd

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rasalas/hoist/internal/config"
	"github.com/rasalas/hoist/internal/meta"
	"github.com/rasalas/hoist/internal/remote"
	"github.com/rasalas/hoist/internal/remote/remotetest"
	"github.com/rasalas/hoist/internal/secret"
)

// fakeServer routes every connection to mem for the duration of the test.
func fakeServer(t *testing.T, files map[string]string) *remotetest.Mem {
	t.Helper()
	mem := remotetest.NewMem(files)
	old := dialRemote
	dialRemote = func(context.Context, remote.Options) (remote.Client, error) { return mem, nil }
	t.Cleanup(func() { dialRemote = old })
	return mem
}

// fakeServerClient routes every connection to c.
func fakeServerClient(t *testing.T, c remote.Client) {
	t.Helper()
	old := dialRemote
	dialRemote = func(context.Context, remote.Options) (remote.Client, error) { return c, nil }
	t.Cleanup(func() { dialRemote = old })
}

// atBase is the server as it looked at the project's base commit.
func atBase() map[string]string {
	return map[string]string{"/www/index.php": "v1", "/www/old.php": "x"}
}

func mustGet(t *testing.T, m *remotetest.Mem, p string) string {
	t.Helper()
	s, ok := m.Get(p)
	if !ok {
		t.Fatalf("%s missing on the server; have %v", p, m.Paths())
	}
	return s
}

func TestPushWritesMarkerThatBecomesTheBase(t *testing.T) {
	dir := project(t, "staging")
	mem := fakeServer(t, atBase())
	out, errOut, code := run(t, dir, "push", "--yes", "--delete")
	if code != 0 {
		t.Fatalf("code %d\n%s\n%s", code, out, errOut)
	}
	if got := mustGet(t, mem, "/www/index.php"); got != "v2" {
		t.Errorf("index.php = %q", got)
	}
	if _, ok := mem.Get("/www/old.php"); ok {
		t.Error("old.php should be deleted")
	}
	m, err := meta.ParseMarker([]byte(mustGet(t, mem, "/www/.hoist/deployed.json")))
	if err != nil || m.Target != "web" || m.Backup == "" || m.Uncommitted {
		t.Fatalf("marker %+v, %v (the untracked .hoist/config.toml must not count as an uncommitted edit)", m, err)
	}
	if !strings.Contains(mustGet(t, mem, "/www/.hoist/.htaccess"), "Deny from all") {
		t.Error(".htaccess should deny access")
	}
	for _, p := range mem.Paths() {
		if strings.Contains(p, ".hoist-") {
			t.Errorf("leftover temp file %s", p)
		}
	}

	out, errOut, code = run(t, dir, "status")
	if code != 0 || !strings.Contains(out, "deployed ") || !strings.Contains(out, "Nothing to hoist") || strings.Contains(out, "uncommitted") {
		t.Errorf("status after push: code %d\n%s\n%s", code, out, errOut)
	}
}

func TestSinceRemoteWithoutMarkerStops(t *testing.T) {
	dir := project(t, "staging")
	fakeServer(t, atBase())
	_, errOut, code := run(t, dir, "push", "--yes", "--since", "remote")
	if code != exitUsage || !strings.Contains(errOut, "--since") {
		t.Errorf("code %d, stderr:\n%s", code, errOut)
	}
}

func TestDriftStopsPushUnlessForced(t *testing.T) {
	dir := project(t, "staging")
	files := atBase()
	files["/www/index.php"] = "hotfix on the server"
	mem := fakeServer(t, files)
	out, errOut, code := run(t, dir, "push", "--yes", "--show-diff")
	if code != exitDrift {
		t.Fatalf("code %d\n%s\n%s", code, out, errOut)
	}
	all := out + errOut
	if !strings.Contains(all, "index.php") || !strings.Contains(all, "+hotfix on the server") {
		t.Errorf("drift report should name the file and show the diff:\n%s", all)
	}
	if got := mustGet(t, mem, "/www/index.php"); got != "hotfix on the server" {
		t.Error("a blocked push must not touch the server")
	}
	if _, ok := mem.Get("/www/.hoist/deployed.json"); ok {
		t.Error("no marker after a blocked push")
	}
	if _, _, code = run(t, dir, "push", "--yes", "--force"); code != 0 {
		t.Fatalf("--force: code %d", code)
	}
	if got := mustGet(t, mem, "/www/index.php"); got != "v2" {
		t.Errorf("--force should overwrite, got %q", got)
	}
}

func TestPushJSON(t *testing.T) {
	dir := project(t, "staging")
	fakeServer(t, atBase())
	out, errOut, code := run(t, dir, "push", "--yes", "--json")
	if code != 0 {
		t.Fatalf("code %d\n%s", code, errOut)
	}
	var doc struct {
		Schema    int    `json:"schema"`
		Command   string `json:"command"`
		Result    string `json:"result"`
		ExitCode  int    `json:"exit_code"`
		Backup    string `json:"backup"`
		MarkerSet bool   `json:"marker_written"`
		Base      struct {
			Mode string `json:"mode"`
		} `json:"base"`
		Files []struct {
			Path, Op, Status string
		} `json:"files"`
	}
	if err := json.Unmarshal([]byte(out), &doc); err != nil {
		t.Fatalf("stdout is not one JSON document: %v\n%s", err, out)
	}
	if doc.Schema != 1 || doc.Command != "push" || doc.Result != "complete" || doc.ExitCode != 0 || !doc.MarkerSet || doc.Backup == "" {
		t.Errorf("unexpected JSON: %+v", doc)
	}
	if doc.Base.Mode != "merge-base" || len(doc.Files) != 1 || doc.Files[0].Path != "index.php" || doc.Files[0].Status != "done" {
		t.Errorf("unexpected JSON files/base: %+v", doc)
	}
}

func TestRollbackRestoresThePreviousState(t *testing.T) {
	dir := project(t, "staging")
	mem := fakeServer(t, atBase())
	if _, errOut, code := run(t, dir, "push", "--yes", "--delete"); code != 0 {
		t.Fatalf("push: %d %s", code, errOut)
	}
	out, errOut, code := run(t, dir, "rollback", "--yes")
	if code != 0 {
		t.Fatalf("rollback: code %d\n%s\n%s", code, out, errOut)
	}
	if got := mustGet(t, mem, "/www/index.php"); got != "v1" {
		t.Errorf("index.php = %q", got)
	}
	if got := mustGet(t, mem, "/www/old.php"); got != "x" {
		t.Errorf("old.php = %q", got)
	}
	if _, ok := mem.Get("/www/.hoist/deployed.json"); ok {
		t.Error("the marker did not exist before the push and should be gone")
	}
	_, errOut, code = run(t, dir, "rollback", "--yes")
	if code != exitUsage {
		t.Errorf("a second rollback has nothing left to undo: code %d %s", code, errOut)
	}
	out, _, _ = run(t, dir, "rollback", "--list")
	if !strings.Contains(out, "rolled back by") || !strings.Contains(out, "rollback") {
		t.Errorf("list:\n%s", out)
	}
}

func TestRollbackRefusesWhenSomeoneDeployedSince(t *testing.T) {
	dir := project(t, "staging")
	mem := fakeServer(t, atBase())
	if _, _, code := run(t, dir, "push", "--yes"); code != 0 {
		t.Fatal(code)
	}
	backups, _ := filepath.Glob(filepath.Join(dir, ".hoist/backups/*-web"))
	if len(backups) != 1 {
		t.Fatalf("backups: %v", backups)
	}
	mem.Files["/www/.hoist/deployed.json"] = []byte(`{"schema":1,"commit":"` + strings.Repeat("a", 40) + `"}`)
	_, errOut, code := run(t, dir, "rollback", "--yes")
	if code != exitDrift || !strings.Contains(errOut, "deploy marker") {
		t.Errorf("code %d: %s", code, errOut)
	}
}

func TestSinceDateResolvesACommit(t *testing.T) {
	dir := project(t, "")
	out, errOut, code := run(t, dir, "status", "--offline", "--since-date", "2090-01-01")
	if code != 0 || !strings.Contains(out, "HEAD") {
		t.Errorf("code %d\n%s\n%s", code, out, errOut)
	}
	_, errOut, code = run(t, dir, "status", "--offline", "--since-date", "1990-01-01")
	if code != exitUsage {
		t.Errorf("no commit before 1990: code %d %s", code, errOut)
	}
}

type scriptedPrompter struct{ asked []string }

func (p *scriptedPrompter) PromptSecret(req secret.Request, checked []secret.Check, canStore bool) (string, bool, error) {
	p.asked = append(p.asked, req.Key)
	return "typed-again", false, nil
}

func TestRejectedPasswordIsAskedOnce(t *testing.T) {
	t.Setenv("HOIST_TEST_PW", "stale")
	var got []string
	old := dialRemote
	dialRemote = func(_ context.Context, o remote.Options) (remote.Client, error) {
		pw, err := o.Password()
		if err != nil {
			return nil, err
		}
		got = append(got, pw)
		if pw != "typed-again" {
			return nil, &remote.AuthError{Err: errors.New("530 Login incorrect")}
		}
		return remotetest.NewMem(nil), nil
	}
	t.Cleanup(func() { dialRemote = old })

	p := &scriptedPrompter{}
	tg := &config.Target{Name: "web", Protocol: "ftp", Host: "h.example.invalid", User: "u", Password: "env:HOIST_TEST_PW"}
	c := &connector{target: tg, prompter: p, warn: func(string) {}}
	if _, err := c.dial(context.Background()); err != nil {
		t.Fatal(err)
	}
	if strings.Join(got, ",") != "stale,typed-again" || len(p.asked) != 1 {
		t.Errorf("passwords tried %v, prompts %v", got, p.asked)
	}

	// Without anyone to ask, the rejection is final.
	got = nil
	c = &connector{target: tg, warn: func(string) {}}
	if _, err := c.dial(context.Background()); err == nil || len(got) != 1 {
		t.Errorf("non-interactive: err %v, tries %v", err, got)
	}
}

func TestVerifyReportsMissingDifferentAndExtraFiles(t *testing.T) {
	dir := project(t, "staging")
	write(t, dir, "img/logo.svg", "<svg/>")
	git(t, dir, "add", "-A")
	git(t, dir, "commit", "-qm", "logo")
	mem := fakeServer(t, map[string]string{
		"/www/index.php":            "v3", // same size, other content
		"/www/stray.txt":            "?",
		"/www/.hoist/deployed.json": "{}",
	})
	out, errOut, code := run(t, dir, "verify", "--extra")
	if code != exitDrift {
		t.Fatalf("code %d\n%s\n%s", code, out, errOut)
	}
	for _, want := range []string{"missing on the server  img/logo.svg", "different  index.php  (same size, different content)", "only on the server  stray.txt", "2 of 2 files do not match"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
	if _, body, _ := strings.Cut(out, "compared with"); strings.Contains(body, ".hoist") {
		t.Errorf(".hoist must not be reported:\n%s", out)
	}

	// --fast only compares sizes, so the same-size edit passes.
	mem.Files["/www/img/logo.svg"] = []byte("<svg/>")
	mem.Dirs["/www/img"] = true
	if out, _, code = run(t, dir, "verify", "--fast"); code != 0 {
		t.Errorf("--fast: code %d\n%s", code, out)
	}
	if _, _, code = run(t, dir, "verify"); code != exitDrift {
		t.Errorf("content check should catch index.php, code %d", code)
	}
	mem.Files["/www/index.php"] = []byte("v2")
	out, errOut, code = run(t, dir, "verify", "--json")
	if code != 0 {
		t.Fatalf("code %d\n%s\n%s", code, out, errOut)
	}
	var doc struct {
		Result  string `json:"result"`
		Checked int    `json:"checked"`
	}
	if err := json.Unmarshal([]byte(out), &doc); err != nil || doc.Result != "match" || doc.Checked != 2 {
		t.Errorf("json %+v %v\n%s", doc, err, out)
	}
}

func TestVerifyRefComparesThatCommit(t *testing.T) {
	dir := project(t, "staging")
	fakeServer(t, atBase())
	if out, errOut, code := run(t, dir, "verify", "--ref", "origin/main"); code != 0 {
		t.Fatalf("the server holds origin/main: code %d\n%s\n%s", code, out, errOut)
	}
	if _, _, code := run(t, dir, "verify"); code != exitDrift {
		t.Errorf("HEAD differs from the server, code %d", code)
	}
}

func TestVerifySinceChecksDeletesAreGone(t *testing.T) {
	dir := project(t, "staging")
	fakeServer(t, map[string]string{"/www/index.php": "v2", "/www/old.php": "x"})
	out, _, code := run(t, dir, "verify", "--since", "origin/main")
	if code != exitDrift || !strings.Contains(out, "deleted locally, still on the server  old.php") {
		t.Errorf("code %d\n%s", code, out)
	}
}

func TestCleanRemovesLeftovers(t *testing.T) {
	dir := project(t, "staging")
	mem := fakeServer(t, map[string]string{
		"/www/index.php":                            "v2",
		"/www/.index.php.hoist-ab12.tmp":            "half",
		"/www/sub/.a.css.hoist-ab12.tmp.bak":        "old",
		"/www/.hoist/.deployed.json.hoist-ab12.tmp": "{}",
	})
	out, _, code := run(t, dir, "clean", "--dry-run")
	if code != 0 || !strings.Contains(out, "3 files") {
		t.Fatalf("code %d\n%s", code, out)
	}
	if _, _, code = run(t, dir, "clean"); code != exitUsage {
		t.Errorf("non-interactive clean needs --yes, code %d", code)
	}
	if _, _, code = run(t, dir, "clean", "--yes"); code != 0 {
		t.Fatal(code)
	}
	if got := mem.Paths(); len(got) != 1 || got[0] != "/www/index.php" {
		t.Errorf("server after clean: %v", got)
	}
}

func TestCleanOnLiveNeedsAPlan(t *testing.T) {
	dir := project(t, "")
	mem := fakeServer(t, map[string]string{
		"/www/index.php":                 "v2",
		"/www/.index.php.hoist-ab12.tmp": "half",
	})
	if _, _, code := run(t, dir, "clean", "--yes"); code != exitUsage {
		t.Fatalf("clean --yes on LIVE: code %d", code)
	}
	if _, ok := mem.Get("/www/.index.php.hoist-ab12.tmp"); !ok {
		t.Fatal("--yes removed a leftover on LIVE")
	}
	planID := func() string {
		out, errOut, code := run(t, dir, "clean", "--plan")
		if code != 0 {
			t.Fatalf("clean --plan: code %d\n%s\n%s", code, out, errOut)
		}
		i := strings.Index(out, "clean --apply ")
		if i < 0 {
			t.Fatalf("no apply line:\n%s", out)
		}
		return strings.Fields(out[i+len("clean --apply "):])[0]
	}
	id := planID()
	if err := mem.Upload(context.Background(), strings.NewReader("new"), "/www/.a.css.hoist-cd34.tmp"); err != nil {
		t.Fatal(err)
	}
	if _, _, code := run(t, dir, "clean", "--apply", id); code != exitDrift {
		t.Fatalf("apply after a new leftover: code %d", code)
	}
	if _, ok := mem.Get("/www/.index.php.hoist-ab12.tmp"); !ok {
		t.Fatal("a refused plan removed files")
	}
	id = planID()
	if out, errOut, code := run(t, dir, "clean", "--apply", id); code != 0 {
		t.Fatalf("apply: code %d\n%s\n%s", code, out, errOut)
	}
	if got := mem.Paths(); len(got) != 1 || got[0] != "/www/index.php" {
		t.Errorf("server after clean: %v", got)
	}
}
