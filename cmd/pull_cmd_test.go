package cmd

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rasalas/hoist/internal/private"
	"github.com/rasalas/hoist/internal/remote/remotetest"
)

const pullBase = "a\nb\nc\nd\ne\n"

// pulledProject deploys a five-line index.php, so the marker's commit is
// the base of the next pull.
func pulledProject(t *testing.T) (string, *remotetest.Mem) {
	t.Helper()
	dir := project(t, "staging")
	commitChange(t, dir, "index.php", pullBase)
	mem := fakeServer(t, atBase())
	if out, errOut, code := run(t, dir, "push", "--yes", "--delete"); code != 0 {
		t.Fatalf("first push: code %d\n%s\n%s", code, out, errOut)
	}
	return dir, mem
}

func readLocal(t *testing.T, dir, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, name))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// pullBackups are the previous local files pull kept, by path.
func pullBackups(t *testing.T, dir string) map[string]string {
	t.Helper()
	out := map[string]string{}
	runs, _ := filepath.Glob(filepath.Join(dir, ".hoist/pulls/*/files"))
	for _, r := range runs {
		_ = filepath.Walk(r, func(p string, fi os.FileInfo, err error) error {
			if err == nil && fi.Mode().IsRegular() {
				rel, _ := filepath.Rel(r, p)
				b, _ := os.ReadFile(p)
				out[filepath.ToSlash(rel)] = string(b)
				if err := private.Check(p); err != nil {
					t.Errorf("backup %s: %v", rel, err)
				}
			}
			return nil
		})
	}
	return out
}

func TestPullMergesAndTheNextPushUploadsTheMerge(t *testing.T) {
	t.Parallel()
	dir, mem := pulledProject(t)
	mem.Put("/www/index.php", "A\nb\nc\nd\ne\n")
	write(t, dir, "index.php", "a\nb\nc\nd\nE\n")
	out, errOut, code := run(t, dir, "pull")
	if code != 0 {
		t.Fatalf("pull: code %d\n%s\n%s", code, out, errOut)
	}
	if got := readLocal(t, dir, "index.php"); got != "A\nb\nc\nd\nE\n" {
		t.Errorf("merged %q", got)
	}
	if b := pullBackups(t, dir); b["index.php"] != "a\nb\nc\nd\nE\n" {
		t.Errorf("backups %v", b)
	}
	if !strings.Contains(out, "merged  index.php") || !strings.Contains(out, ".hoist/pulls/") {
		t.Errorf("output:\n%s", out)
	}
	// The push expects the server's version now, and uploads the merge.
	out, errOut, code = run(t, dir, "push", "--yes")
	if code != 0 {
		t.Fatalf("push after pull: code %d\n%s\n%s", code, out, errOut)
	}
	if got := mustGet(t, mem, "/www/index.php"); got != "A\nb\nc\nd\nE\n" {
		t.Errorf("server %q", got)
	}
	if !strings.Contains(out, "merged with the server") {
		t.Errorf("the plan should mark the merged file:\n%s", out)
	}
	if b, err := os.ReadFile(filepath.Join(dir, ".hoist/pulls/pulled.json")); err != nil || strings.Contains(string(b), "index.php") {
		t.Errorf("the record should be cleared after the upload: %s %v", b, err)
	}
}

func TestPushAfterPullStopsWhenTheServerChangedAgain(t *testing.T) {
	t.Parallel()
	dir, mem := pulledProject(t)
	mem.Put("/www/index.php", "A\nb\nc\nd\ne\n")
	if _, errOut, code := run(t, dir, "pull"); code != 0 {
		t.Fatalf("pull: code %d\n%s", code, errOut)
	}
	mem.Put("/www/index.php", "A\nb\nc\nD\ne\n")
	out, errOut, code := run(t, dir, "push", "--yes")
	if code != exitDrift || mustGet(t, mem, "/www/index.php") != "A\nb\nc\nD\ne\n" {
		t.Fatalf("code %d\n%s\n%s", code, out, errOut)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, ".hoist/pulls/pulled.json")); strings.Contains(string(b), "index.php") {
		t.Errorf("a record that no longer matches the server is dropped: %s", b)
	}
	// A second pull merges the new change on top.
	if _, errOut, code := run(t, dir, "pull"); code != 0 || readLocal(t, dir, "index.php") != "A\nb\nc\nD\ne\n" {
		t.Fatalf("second pull: code %d %q\n%s", code, readLocal(t, dir, "index.php"), errOut)
	}
}

// A second pull merges against the server copy the first one merged, so a
// new server change next to the first one is not a conflict.
func TestSecondPullMergesAgainstTheLastPulledCopy(t *testing.T) {
	t.Parallel()
	dir, mem := pulledProject(t)
	mem.Put("/www/index.php", "A\nb\nc\nd\ne\n")
	write(t, dir, "index.php", "a\nb\nc\nd\nE\n")
	if _, errOut, code := run(t, dir, "pull"); code != 0 {
		t.Fatalf("first pull: code %d\n%s", code, errOut)
	}
	copies, _ := filepath.Glob(filepath.Join(dir, ".hoist/pulls/server/*"))
	if len(copies) != 1 {
		t.Fatalf("server copies %v", copies)
	}
	if err := private.Check(copies[0]); err != nil {
		t.Errorf("copy: %v", err)
	}
	mem.Put("/www/index.php", "A\nB\nc\nd\ne\n")
	out, errOut, code := run(t, dir, "pull")
	if code != 0 {
		t.Fatalf("second pull: code %d\n%s\n%s", code, out, errOut)
	}
	if got := readLocal(t, dir, "index.php"); got != "A\nB\nc\nd\nE\n" {
		t.Errorf("merged %q", got)
	}
	// Only the copy the record names stays; the push clears both.
	if copies, _ := filepath.Glob(filepath.Join(dir, ".hoist/pulls/server/*")); len(copies) != 1 {
		t.Errorf("server copies after the second pull %v", copies)
	}
	if _, errOut, code := run(t, dir, "push", "--yes"); code != 0 {
		t.Fatalf("push: code %d\n%s", code, errOut)
	}
	if got := mustGet(t, mem, "/www/index.php"); got != "A\nB\nc\nd\nE\n" {
		t.Errorf("server %q", got)
	}
	if copies, _ := filepath.Glob(filepath.Join(dir, ".hoist/pulls/server/*")); len(copies) != 0 {
		t.Errorf("server copies after the push %v", copies)
	}
}

func TestPullConflictWritesMarkers(t *testing.T) {
	t.Parallel()
	dir, mem := pulledProject(t)
	mem.Put("/www/index.php", "server\nb\nc\nd\ne\n")
	write(t, dir, "index.php", "local\nb\nc\nd\ne\n")
	out, errOut, code := run(t, dir, "pull", "--json")
	if code != exitDrift {
		t.Fatalf("code %d\n%s\n%s", code, out, errOut)
	}
	got := readLocal(t, dir, "index.php")
	for _, want := range []string{"<<<<<<< local", "local\n", "server\n", ">>>>>>> server"} {
		if !strings.Contains(got, want) {
			t.Errorf("conflict file lacks %q:\n%s", want, got)
		}
	}
	var doc struct {
		Command, Result string
		ExitCode        int `json:"exit_code"`
		Files           []struct {
			Path, Status string
			Conflicts    int
		}
	}
	if err := json.Unmarshal([]byte(out), &doc); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if doc.Command != "pull" || doc.Result != "conflict" || doc.ExitCode != 3 || len(doc.Files) != 1 || doc.Files[0].Status != "conflict" || doc.Files[0].Conflicts != 1 {
		t.Errorf("json %+v", doc)
	}
	if b := pullBackups(t, dir); b["index.php"] != "local\nb\nc\nd\ne\n" {
		t.Errorf("backups %v", b)
	}
}

func TestPullWithoutABase(t *testing.T) {
	t.Parallel()
	dir := project(t, "staging")
	fakeServer(t, map[string]string{"/www/index.php": "v1\nfrom the server\n", "/www/new.php": "only there"})
	write(t, dir, "index.php", "v1\nlocal\n")
	// Finding drift needs the deployed commit.
	if _, errOut, code := run(t, dir, "pull"); code != exitUsage || !strings.Contains(errOut, "no deploy marker") {
		t.Fatalf("code %d\n%s", code, errOut)
	}
	out, errOut, code := run(t, dir, "pull", "index.php", "new.php")
	if code != exitDrift {
		t.Fatalf("code %d\n%s\n%s", code, out, errOut)
	}
	got := readLocal(t, dir, "index.php")
	if !strings.HasPrefix(got, "v1\n<<<<<<< local\nlocal\n=======\nfrom the server\n>>>>>>> server\n") {
		t.Errorf("two-way conflict over the differing region only:\n%s", got)
	}
	if readLocal(t, dir, "new.php") != "only there" || !strings.Contains(out, "added from the server  new.php") {
		t.Errorf("a named server-only file is written:\n%s", out)
	}
}

func TestPullLeavesBinaryFilesToTheirsOrOurs(t *testing.T) {
	t.Parallel()
	dir, mem := pulledProject(t)
	commitChange(t, dir, "logo.bin", "\x00base")
	if _, errOut, code := run(t, dir, "push", "--yes"); code != 0 {
		t.Fatal(errOut)
	}
	mem.Put("/www/logo.bin", "\x00server")
	write(t, dir, "logo.bin", "\x00local")
	out, errOut, code := run(t, dir, "pull")
	if code != exitDrift || readLocal(t, dir, "logo.bin") != "\x00local" || !strings.Contains(out+errOut, "binary") {
		t.Fatalf("code %d\n%s\n%s", code, out, errOut)
	}
	if _, errOut, code = run(t, dir, "pull", "--ours", "logo.bin"); code != 0 || readLocal(t, dir, "logo.bin") != "\x00local" {
		t.Fatalf("--ours: code %d\n%s", code, errOut)
	}
	// --ours keeps the local file, and the push replaces the server's without drift.
	if out, errOut, code = run(t, dir, "push", "--yes"); code != 0 || mustGet(t, mem, "/www/logo.bin") != "\x00local" {
		t.Fatalf("push after --ours: code %d\n%s\n%s", code, out, errOut)
	}
	mem.Put("/www/logo.bin", "\x00server again")
	if _, errOut, code = run(t, dir, "pull", "--theirs", "logo.bin"); code != 0 || readLocal(t, dir, "logo.bin") != "\x00server again" {
		t.Fatalf("--theirs: code %d\n%s", code, errOut)
	}
	if _, errOut, code := run(t, dir, "pull", "--theirs", "--ours"); code != exitUsage {
		t.Errorf("--theirs with --ours: code %d %s", code, errOut)
	}
}

func TestPullMergesAgainstTheUploadedUncommittedFile(t *testing.T) {
	t.Parallel()
	dir, mem := pulledProject(t)
	write(t, dir, "index.php", "a\nb\nc\nd\nwip\n")
	if _, errOut, code := run(t, dir, "push", "--yes", "-u"); code != 0 {
		t.Fatal(errOut)
	}
	mem.Put("/www/index.php", "hot\nb\nc\nd\nwip\n")
	out, errOut, code := run(t, dir, "pull")
	if code != 0 || readLocal(t, dir, "index.php") != "hot\nb\nc\nd\nwip\n" {
		t.Fatalf("code %d %q\n%s\n%s", code, readLocal(t, dir, "index.php"), out, errOut)
	}
	// Once the local file moved on from the upload there is no base: a two-way conflict.
	write(t, dir, "index.php", "a\nb\nc\nd\nwip2\n")
	mem.Put("/www/index.php", "hot2\nb\nc\nd\nwip\n")
	if _, _, code := run(t, dir, "pull"); code != exitDrift {
		t.Fatalf("code %d", code)
	}
}

func TestPullOnAReleaseTarget(t *testing.T) {
	t.Parallel()
	dir := sshProject(t, "")
	commitChange(t, dir, "index.php", pullBase)
	mem, _ := releaseServer(t, nil)
	if _, errOut, code := run(t, dir, "push", "--yes"); code != 0 {
		t.Fatal(errOut)
	}
	first := currentRelease(t, mem)
	mem.Rewrite("/www/releases/"+first+"/index.php", "A\nb\nc\nd\ne\n")
	write(t, dir, "index.php", "a\nb\nc\nd\nE\n")
	out, errOut, code := run(t, dir, "pull")
	if code != 0 || readLocal(t, dir, "index.php") != "A\nb\nc\nd\nE\n" {
		t.Fatalf("code %d\n%s\n%s", code, out, errOut)
	}
	out, errOut, code = run(t, dir, "push", "--yes")
	if code != 0 {
		t.Fatalf("push after pull: code %d\n%s\n%s", code, out, errOut)
	}
	if id := currentRelease(t, mem); id == first || mustGet(t, mem.Mem, "/www/current/index.php") != "A\nb\nc\nd\nE\n" {
		t.Errorf("release %s: %q", id, mustGet(t, mem.Mem, "/www/current/index.php"))
	}
	if b, _ := os.ReadFile(filepath.Join(dir, ".hoist/pulls/pulled.json")); strings.Contains(string(b), "index.php") {
		t.Errorf("record after the release: %s", b)
	}
}

func TestPullRefusesASharedPath(t *testing.T) {
	t.Parallel()
	dir := sshProject(t, "shared = [\".env\"]\n")
	releaseServer(t, map[string]string{"/www/shared/.env": "A=1"})
	if _, errOut, code := run(t, dir, "push", "--yes"); code != 0 {
		t.Fatal(errOut)
	}
	if _, errOut, code := run(t, dir, "pull", ".env"); code != exitUsage || !strings.Contains(errOut, "shared/") {
		t.Errorf("code %d\n%s", code, errOut)
	}
}
