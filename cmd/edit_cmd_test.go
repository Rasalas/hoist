package cmd

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/rasalas/hoist/internal/app"
	"github.com/rasalas/hoist/internal/deploy"
	"github.com/rasalas/hoist/internal/remote"
	"github.com/rasalas/hoist/internal/remote/remotetest"
	"github.com/rasalas/hoist/internal/ui/prompt"
)

// editEnv pretends to run in a terminal, uses script as the editor and keeps
// hoist's temp folders in a directory the test can inspect.
func editEnv(t *testing.T, script string, answers ...string) (tmp string) {
	t.Helper()
	rt := testRuntime(t)
	rt.StdinTTY, rt.StdoutTTY = true, true
	tmp = t.TempDir()
	rt.TempDir = tmp
	bin := filepath.Join(t.TempDir(), "fake-editor")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\n"+script+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	setenv(t, "VISUAL", bin)
	rt.Line = func(q string) (string, error) {
		if len(answers) == 0 {
			t.Errorf("unexpected prompt %q", q)
			return "", errors.New("no answer")
		}
		a := answers[0]
		answers = answers[1:]
		return a, nil
	}
	rt.YesNo = func(q string, def bool) (bool, error) {
		a, err := rt.Line(q)
		return a == "y", err
	}
	return tmp
}

func leftovers(t *testing.T, tmp string) []string {
	t.Helper()
	m, _ := filepath.Glob(filepath.Join(tmp, "hoist-edit-*"))
	return m
}

func editServer() map[string]string {
	s := atBase()
	s["/www/.htaccess"] = "Deny from all\n"
	s["/www/img/logo.png"] = "PNG\x00\x01"
	s["/www/.hoist/deployed.json"] = "{\"schema\":1}"
	return s
}

func TestEditNeedsATerminal(t *testing.T) {
	t.Parallel()
	dir := project(t, "staging")
	fakeServer(t, editServer())
	_, errOut, code := run(t, dir, "edit", ".htaccess", "--yes")
	if code != exitUsage || !strings.Contains(errOut, "needs a terminal") {
		t.Errorf("code %d: %s", code, errOut)
	}
}

func TestEditUploadsWithABackupThatRollbackUndoes(t *testing.T) {
	t.Parallel()
	dir := project(t, "staging")
	srv := editServer()
	delete(srv, "/www/.hoist/deployed.json")
	mem := fakeServer(t, srv)
	tmp := editEnv(t, `echo "Header set X-Test 1" >> "$1"`)
	out, errOut, code := run(t, dir, "--plain", "edit", ".htaccess", "--yes")
	if code != 0 {
		t.Fatalf("code %d\n%s\n%s", code, out, errOut)
	}
	if got := mustGet(t, mem, "/www/.htaccess"); got != "Deny from all\nHeader set X-Test 1\n" {
		t.Errorf(".htaccess = %q", got)
	}
	for _, want := range []string{"+Header set X-Test 1", "backup 2", "undo with hoist rollback"} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
	if _, ok := mem.Get("/www/.hoist/deployed.json"); ok {
		t.Error("edit must not write a deploy marker")
	}
	if l := leftovers(t, tmp); len(l) > 0 {
		t.Errorf("temp folders left: %v", l)
	}

	out, _, _ = run(t, dir, "rollback", "--list")
	if !strings.Contains(out, " edit ") {
		t.Errorf("backup list lacks the edit:\n%s", out)
	}
	out, errOut, code = run(t, dir, "rollback", "--yes")
	if code != 0 {
		t.Fatalf("rollback code %d\n%s\n%s", code, out, errOut)
	}
	if got := mustGet(t, mem, "/www/.htaccess"); got != "Deny from all\n" {
		t.Errorf("after rollback .htaccess = %q", got)
	}
}

func TestEditWithoutChangesUploadsNothing(t *testing.T) {
	t.Parallel()
	dir := project(t, "staging")
	mem := fakeServer(t, editServer())
	tmp := editEnv(t, "true")
	out, errOut, code := run(t, dir, "--plain", "edit", ".htaccess", "--yes")
	if code != 0 || !strings.Contains(out, "No changes") {
		t.Fatalf("code %d\n%s\n%s", code, out, errOut)
	}
	if mustGet(t, mem, "/www/.htaccess") != "Deny from all\n" || len(leftovers(t, tmp)) > 0 {
		t.Error("server or temp folder changed")
	}
	if ds, _ := filepath.Glob(filepath.Join(dir, ".hoist", "backups", "2*")); len(ds) > 0 {
		t.Errorf("backups written: %v", ds)
	}
}

func TestEditorFailureUploadsNothingAndCleansUp(t *testing.T) {
	t.Parallel()
	dir := project(t, "staging")
	mem := fakeServer(t, editServer())
	tmp := editEnv(t, `echo changed > "$1"; exit 1`)
	_, errOut, code := run(t, dir, "--plain", "edit", ".htaccess", "--yes")
	if code != exitFailure || !strings.Contains(errOut, "nothing uploaded") {
		t.Errorf("code %d: %s", code, errOut)
	}
	if mustGet(t, mem, "/www/.htaccess") != "Deny from all\n" || len(leftovers(t, tmp)) > 0 {
		t.Error("server or temp folder changed")
	}
}

func TestEditRefusals(t *testing.T) {
	t.Parallel()
	dir := project(t, "staging")
	fakeServer(t, editServer())
	for _, c := range []struct {
		args []string
		want string
	}{
		{[]string{"new.php"}, "--from"},
		{[]string{"img"}, "is a directory"},
		{[]string{"img/logo.png"}, "binary"},
		{[]string{".hoist/deployed.json"}, ".hoist/"},
		{[]string{".htaccess", "--max-size", "4"}, "--max-size"},
		{[]string{".htaccess", "--max-size", "lots"}, "--max-size"},
	} {
		tmp := editEnv(t, `echo x >> "$1"`)
		_, errOut, code := run(t, dir, append([]string{"--plain", "edit", "--yes"}, c.args...)...)
		if code != exitUsage || !strings.Contains(errOut, c.want) {
			t.Errorf("%v: code %d: %s", c.args, code, errOut)
		}
		if l := leftovers(t, tmp); len(l) > 0 {
			t.Errorf("%v: temp folders left: %v", c.args, l)
		}
	}
}

func TestEditStopsWhenTheServerChangedMeanwhile(t *testing.T) {
	t.Parallel()
	dir := project(t, "staging")
	mem := remotetest.NewMem(editServer())
	downloads := 0
	f := &remotetest.Faults{Client: mem, OnDownload: func(p string) error {
		if p == "/www/.htaccess" {
			if downloads++; downloads == 2 {
				_ = mem.Upload(context.Background(), strings.NewReader("Deny from all\n# someone else\n"), p)
			}
		}
		return nil
	}}
	testRuntime(t).Dial = func(context.Context, remote.Options) (remote.Client, error) { return f, nil }

	tmp := editEnv(t, `echo mine >> "$1"`)
	out, errOut, code := run(t, dir, "--plain", "edit", ".htaccess", "--yes")
	if code != exitDrift {
		t.Fatalf("code %d\n%s\n%s", code, out, errOut)
	}
	if got := mustGet(t, mem, "/www/.htaccess"); got != "Deny from all\n# someone else\n" {
		t.Errorf("server copy overwritten: %q", got)
	}
	if !strings.Contains(out, "+# someone else") || !strings.Contains(out, "kept at") {
		t.Errorf("missing diff or kept-copy note:\n%s\n%s", out, errOut)
	}
	kept := leftovers(t, tmp)
	if len(kept) != 1 {
		t.Fatalf("want the edited copy kept, have %v", kept)
	}
	data, err := os.ReadFile(filepath.Join(kept[0], ".htaccess"))
	if err != nil || string(data) != "Deny from all\nmine\n" {
		t.Errorf("kept copy %q, %v", data, err)
	}
	if fi, _ := os.Stat(filepath.Join(kept[0], ".htaccess")); fi.Mode().Perm() != 0o600 {
		t.Errorf("kept copy mode %v", fi.Mode().Perm())
	}
	if bs, _ := (deploy.Backups{Dir: filepath.Join(dir, ".hoist", "backups")}).List(""); len(bs) > 0 {
		t.Errorf("backup of the aborted upload left: %v", bs[0].ID)
	}
	if ds, _ := filepath.Glob(filepath.Join(dir, ".hoist", "backups", "2*")); len(ds) > 0 {
		t.Errorf("backup folders left: %v", ds)
	}
}

func TestEditAgainThenUploadOnALiveTarget(t *testing.T) {
	t.Parallel()
	dir := project(t, "")
	mem := fakeServer(t, editServer())
	// Prompts: edit again, upload, then "write to working tree?" (index.php is tracked).
	editEnv(t, `echo more >> "$1"`, "e", "u", "y")
	out, errOut, code := run(t, dir, "--plain", "edit", "index.php")
	if code != 0 {
		t.Fatalf("code %d\n%s\n%s", code, out, errOut)
	}
	want := "v1more\nmore\n"
	if got := mustGet(t, mem, "/www/index.php"); got != want {
		t.Errorf("server index.php = %q", got)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "index.php")); string(b) != want {
		t.Errorf("working tree index.php = %q", b)
	}
	if !strings.Contains(out, "tracked in git") {
		t.Errorf("no tracked-file warning:\n%s", out)
	}
	b, err := deploy.Backups{Dir: filepath.Join(dir, ".hoist", "backups")}.Latest("web")
	if err != nil || b.Kind != deploy.KindEdit || b.WroteMarker {
		t.Errorf("latest backup %+v, %v", b, err)
	}
}

func TestEditQuitUploadsNothing(t *testing.T) {
	t.Parallel()
	dir := project(t, "staging")
	mem := fakeServer(t, editServer())
	tmp := editEnv(t, `echo x >> "$1"`, "q")
	_, _, code := run(t, dir, "--plain", "edit", ".htaccess")
	if code != exitAbort || mustGet(t, mem, "/www/.htaccess") != "Deny from all\n" || len(leftovers(t, tmp)) > 0 {
		t.Errorf("code %d", code)
	}
}

// A terminal that closes while hoist asks ends the run like ctrl+c: nothing
// uploaded, the lock released, the temp copy removed.
func TestEditEndsLikeCtrlCWhenTheTerminalCloses(t *testing.T) {
	t.Parallel()
	dir := project(t, "staging")
	mem := fakeServer(t, editServer())
	tmp := editEnv(t, `echo x >> "$1"`)
	rt := testRuntime(t)
	rt.Line = func(string) (string, error) { return "", fmt.Errorf("%w: %v", prompt.ErrInterrupted, syscall.EIO) }
	_, _, code := run(t, dir, "--plain", "edit", ".htaccess")
	if code != exitAbort || mustGet(t, mem, "/www/.htaccess") != "Deny from all\n" || len(leftovers(t, tmp)) > 0 {
		t.Errorf("code %d", code)
	}
	if _, ok := mem.Get("/www/.hoist/lock.json"); ok {
		t.Error("the lock must be released")
	}
}

func TestExitStatusOfASignal(t *testing.T) {
	t.Parallel()
	abort := app.Cancelled(errors.New("interrupted"))
	cases := []struct {
		err  error
		sig  os.Signal
		want int
	}{
		{abort, nil, 130},
		{abort, os.Interrupt, 130},
		{abort, syscall.SIGHUP, 129},
		{abort, syscall.SIGTERM, 143},
		// A failure keeps its code: it says what happened to the server.
		{app.Silent(app.ExitInconsistent), syscall.SIGHUP, 4},
		{nil, syscall.SIGHUP, 0},
	}
	for _, c := range cases {
		if got := exitStatus(c.err, c.sig); got != c.want {
			t.Errorf("exitStatus(%v, %v) = %d, want %d", c.err, c.sig, got, c.want)
		}
	}
}
