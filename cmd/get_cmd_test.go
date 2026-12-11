package cmd

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rasalas/hoist/internal/remote/remotetest"
)

// answerYesNo fakes a person on a terminal who answers each question with the next answer.
func answerYesNo(t *testing.T, answers ...bool) *[]string {
	t.Helper()
	rt := testRuntime(t)
	rt.StdinTTY, rt.StdoutTTY = true, true
	var asked []string
	rt.YesNo = func(q string, def bool) (bool, error) {
		asked = append(asked, q)
		if len(answers) == 0 {
			t.Errorf("unexpected question %q", q)
			return false, nil
		}
		a := answers[0]
		answers = answers[1:]
		return a, nil
	}
	return &asked
}

func getServer() map[string]string {
	s := atBase()
	s["/www/assets/app.css"] = "body{}"
	s["/www/assets/sub/app.js"] = "go()"
	s["/www/assets/debug.log"] = "trace"
	s["/www/assets/.hoist/x"] = "hoist's"
	s["/www/assets/.old.css.hoist-1a2b.tmp"] = "leftover"
	s["/www/.env"] = "DB=server"
	return s
}

func TestGetFolderWithIgnoreRules(t *testing.T) {
	t.Parallel()
	dir := project(t, "staging")
	write(t, dir, ".gitignore", "*.log\n.env\n")
	commitChange(t, dir, "assets/app.css", "body{color:red}") // committed: overwriting loses nothing
	fakeServer(t, getServer())

	// Without a person and without --yes nothing is written.
	_, errOut, code := run(t, dir, "get", "assets")
	if code != exitUsage || !strings.Contains(errOut, "refusing to run hoist get without confirmation") {
		t.Fatalf("code %d: %s", code, errOut)
	}
	if got := readLocal(t, dir, "assets/app.css"); got != "body{color:red}" {
		t.Fatalf("written without confirmation: %q", got)
	}

	out, errOut, code := run(t, dir, "get", "assets", "--yes")
	if code != 0 {
		t.Fatalf("code %d\n%s\n%s", code, out, errOut)
	}
	if readLocal(t, dir, "assets/app.css") != "body{}" || readLocal(t, dir, "assets/sub/app.js") != "go()" {
		t.Error("files not downloaded")
	}
	for _, p := range []string{"assets/debug.log", "assets/.hoist/x", "assets/.old.css.hoist-1a2b.tmp"} {
		if _, err := os.Stat(filepath.Join(dir, p)); err == nil {
			t.Errorf("%s was downloaded", p)
		}
	}
	if b := pullBackups(t, dir); b["assets/app.css"] != "body{color:red}" {
		t.Errorf("backups %v", b)
	}
	for _, want := range []string{"created  assets/sub/app.js", "overwrote  assets/app.css", "skipped 1 ignored file"} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
	// A second get finds nothing to do.
	out, _, code = run(t, dir, "get", "assets", "--yes")
	if code != 0 || !strings.Contains(out, "Nothing to download: the local files match the server") {
		t.Errorf("second get: %d\n%s", code, out)
	}
	// A file named explicitly passes the ignore rules.
	if _, errOut, code := run(t, dir, "get", "assets/debug.log", ".env", "--yes"); code != 0 || readLocal(t, dir, "assets/debug.log") != "trace" || readLocal(t, dir, ".env") != "DB=server" {
		t.Errorf("named ignored files: %d %s", code, errOut)
	}
}

func TestGetProtectsUncommittedChanges(t *testing.T) {
	t.Parallel()
	dir := project(t, "staging")
	fakeServer(t, getServer())
	write(t, dir, "index.php", "local edit") // index.php is committed as v2

	_, errOut, code := run(t, dir, "get", "index.php", "--yes")
	if code != exitUsage || !strings.Contains(errOut, "refusing to overwrite 1 local file with changes in no commit") || !strings.Contains(errOut, "index.php") {
		t.Fatalf("code %d: %s", code, errOut)
	}
	if got := readLocal(t, dir, "index.php"); got != "local edit" {
		t.Fatalf("overwritten: %q", got)
	}
	// A person who says no keeps the file; the run ends like ctrl+c.
	asked := answerYesNo(t, false)
	if _, _, code := run(t, dir, "--plain", "get", "index.php"); code != exitAbort || readLocal(t, dir, "index.php") != "local edit" {
		t.Errorf("declined: code %d, file %q", code, readLocal(t, dir, "index.php"))
	}
	if len(*asked) != 1 || !strings.Contains((*asked)[0], "Overwrite 1 local file with changes in no commit") {
		t.Errorf("asked %q", *asked)
	}

	out, errOut, code := run(t, dir, "get", "index.php", "--yes", "--overwrite", "--json")
	if code != 0 {
		t.Fatalf("code %d\n%s\n%s", code, out, errOut)
	}
	if got := readLocal(t, dir, "index.php"); got != "v1" {
		t.Errorf("index.php = %q", got)
	}
	var doc struct {
		Command, Result, Backup string
		Files                   []struct {
			Path, Status, Remote, Backup, SHA256 string
			Unsaved                              bool
		}
	}
	if err := json.Unmarshal([]byte(out), &doc); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if f := doc.Files; doc.Command != "get" || doc.Result != "downloaded" || len(f) != 1 || f[0].Status != "overwritten" || !f[0].Unsaved ||
		f[0].Remote != "/www/index.php" || f[0].Backup == "" || len(f[0].SHA256) != 64 {
		t.Errorf("%+v", doc)
	}
	if b := pullBackups(t, dir); b["index.php"] != "local edit" {
		t.Errorf("backups %v", b)
	}
}

func TestGetRefusesWhatItMustNotTouch(t *testing.T) {
	t.Parallel()
	dir := project(t, "staging")
	fakeServer(t, getServer())
	for _, args := range [][]string{{".git/config"}, {".hoist"}, {".vscode/sftp.json"}, {"missing.php"}, {"../outside"}} {
		_, errOut, code := run(t, dir, append([]string{"get", "--yes"}, args...)...)
		if code != exitUsage {
			t.Errorf("%v: code %d: %s", args, code, errOut)
		}
	}
}

func TestGetRecordsServerChangesForTheNextPush(t *testing.T) {
	t.Parallel()
	dir, mem := pulledProject(t)
	mem.Put("/www/index.php", "changed on the server\n")
	commitChange(t, dir, "index.php", "a local change on top\n")
	// Without the record the push stops at the drift.
	if _, _, code := run(t, dir, "push", "--yes"); code != 3 {
		t.Fatalf("push before get: code %d, want 3", code)
	}
	out, errOut, code := run(t, dir, "get", "index.php", "--yes")
	if code != 0 {
		t.Fatalf("code %d\n%s\n%s", code, out, errOut)
	}
	if !strings.Contains(out, "hoist push expects it there now") {
		t.Errorf("output:\n%s", out)
	}
	rec, err := os.ReadFile(filepath.Join(dir, ".hoist/pulls/pulled.json"))
	if err != nil || !strings.Contains(string(rec), `"index.php"`) {
		t.Fatalf("pulled record %s %v", rec, err)
	}
	git(t, dir, "commit", "-qam", "take the server's index.php")
	out, errOut, code = run(t, dir, "push", "--yes")
	if code != 0 {
		t.Fatalf("push after get: code %d\n%s\n%s", code, out, errOut)
	}
	if got := mustGet(t, mem, "/www/index.php"); got != "changed on the server\n" {
		t.Errorf("server index.php = %q", got)
	}
}

func TestGetOnAReleaseTarget(t *testing.T) {
	t.Parallel()
	dir, mem, _, id := liveReleaseProject(t, "shared = [\".env\", \"storage/\"]\n",
		map[string]string{"/www/shared/.env": "K=server\n", "/www/shared/storage/app/data.json": "{}"})
	mem.Put("/www/releases/"+id+"/index.php", "hot fix")
	out, errOut, code := run(t, dir, "get", "index.php", ".env", "storage", "--yes", "--overwrite")
	if code != 0 {
		t.Fatalf("code %d\n%s\n%s", code, out, errOut)
	}
	if readLocal(t, dir, "index.php") != "hot fix" || readLocal(t, dir, ".env") != "K=server\n" || readLocal(t, dir, "storage/app/data.json") != "{}" {
		t.Errorf("local files: %s", out)
	}
	// A whole-tree get skips the links into shared/.
	out, errOut, code = run(t, dir, "get", ".", "--yes", "--json")
	if code != 0 {
		t.Fatalf("code %d\n%s\n%s", code, out, errOut)
	}
	var doc struct {
		Skipped []struct{ Path, Reason string }
	}
	if err := json.Unmarshal([]byte(out), &doc); err != nil {
		t.Fatal(err)
	}
	if len(doc.Skipped) != 2 {
		t.Errorf("skipped %+v", doc.Skipped)
	}
}

// A hangup at any server call of hoist get aborts with the working tree untouched.
func TestInterruptWhileGetting(t *testing.T) {
	t.Parallel()
	for n := 1; n < 30; n++ {
		ended := false
		t.Run(fmt.Sprint("call ", n), func(t *testing.T) {
			dir := project(t, "staging")
			commitChange(t, dir, "assets/app.css", "body{color:red}")
			s := interruptAt(t, n, remotetest.NewMem(getServer()))
			stdout, stderr, status, code := runExit(t, dir, "--plain", "get", "assets", "index.php", "--yes")
			if !s.hit.Load() {
				ended = true
				if code != 0 {
					t.Fatalf("uninterrupted run: %d\n%s\n%s", code, stdout, stderr)
				}
				return
			}
			checkAborted(t, "get", stdout, stderr, status, code)
			if readLocal(t, dir, "assets/app.css") != "body{color:red}" || readLocal(t, dir, "index.php") != "v2" {
				t.Error("the working tree changed")
			}
			if m, _ := filepath.Glob(filepath.Join(dir, ".hoist/pulls/.get-*")); len(m) > 0 {
				t.Errorf("staging left behind: %v", m)
			}
		})
		if ended {
			if n < 4 {
				t.Errorf("only %d calls", n)
			}
			return
		}
	}
	t.Error("get never ran to the end")
}
