package cmd

import (
	"encoding/json"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/rasalas/hoist/internal/remote/remotetest"
)

const ignoreDocs = "\nignore = [\"/docs/\", \"/README.md\"]\n"

// What README says about the target's ignore patterns: a path ignored after
// it was deployed is left out of push and verify, and its copy stays on the
// server until hoist clean --ignored removes it.
func TestIgnoringAPathLeavesItsServerCopy(t *testing.T) {
	t.Parallel()
	dir := project(t, "staging")
	git(t, dir, "config", "core.autocrlf", "false")
	write(t, dir, "docs/setup.md", "setup\n")
	write(t, dir, "docs/old.md", "old\n")
	write(t, dir, "README.md", "readme\n")
	git(t, dir, "add", "docs", "README.md")
	git(t, dir, "commit", "-qm", "docs")
	mem := fakeServer(t, atBase())
	if out, errOut, code := run(t, dir, "push", "--yes", "--delete"); code != 0 {
		t.Fatalf("first push: %d\n%s\n%s", code, out, errOut)
	}
	config := readLocal(t, dir, ".hoist/config.toml")
	write(t, dir, ".hoist/config.toml", config+ignoreDocs)
	write(t, dir, "docs/setup.md", "setup 2\n")
	git(t, dir, "rm", "-q", "docs/old.md")
	git(t, dir, "commit", "-qam", "more docs")
	for _, args := range [][]string{{"push", "--yes", "--delete"}, {"push", "--yes", "docs/setup.md"}} {
		if out, _, code := run(t, dir, args...); code != 0 || !strings.Contains(out, "skipped docs/setup.md (ignored)") {
			t.Errorf("%v: %d\n%s", args, code, out)
		}
	}
	if out, _, code := run(t, dir, "push", "--yes", "--all", "--delete"); code != 0 || strings.Contains(out, "docs/") {
		t.Errorf("--all: %d\n%s", code, out)
	}
	if out, _, code := run(t, dir, "verify"); code != 0 || strings.Contains(out, "docs/") {
		t.Errorf("verify: %d\n%s", code, out)
	}
	for _, f := range []string{"docs/setup.md", "docs/old.md", "README.md"} {
		mustGet(t, mem, "/www/"+f)
	}
}

// A release is built without ignored paths, so the next push takes them off the live site.
func TestIgnoredPathsAreNotInTheNextRelease(t *testing.T) {
	t.Parallel()
	dir := sshProject(t, "")
	commitChange(t, dir, "docs/setup.md", "setup\n")
	mem, _ := releaseServer(t, nil)
	if out, errOut, code := run(t, dir, "push", "--yes"); code != 0 {
		t.Fatalf("first push: %d\n%s\n%s", code, out, errOut)
	}
	if _, ok := mem.Get("/www/releases/" + currentRelease(t, mem) + "/docs/setup.md"); !ok {
		t.Fatal("docs/setup.md missing in the first release")
	}
	config := readLocal(t, dir, ".hoist/config.toml")
	write(t, dir, ".hoist/config.toml", strings.Replace(config, "remote_root", "ignore = [\"/docs/\"]\nremote_root", 1))
	commitChange(t, dir, "index.php", "v3")
	if out, errOut, code := run(t, dir, "push", "--yes"); code != 0 {
		t.Fatalf("second push: %d\n%s\n%s", code, out, errOut)
	}
	if _, ok := mem.Get("/www/releases/" + currentRelease(t, mem) + "/docs/setup.md"); ok {
		t.Error("docs/setup.md is in the release built without it")
	}
}

const ignoreInternal = "ignore = [\"/docs/\", \"/docker/\", \"/Dockerfile\", \"/.env\", \"/var/\"]\n"

// internalDocs is a project whose internal documentation and Docker setup
// went live with the first push and are ignored since. The server also has
// files there that git does not know.
func internalDocs(t *testing.T, env string) (string, *remotetest.Mem) {
	t.Helper()
	dir := project(t, "staging")
	git(t, dir, "config", "core.autocrlf", "false")
	write(t, dir, ".gitignore", "*.log\n/docs/both.md\n")
	write(t, dir, "docs/setup.md", "setup 1\n")
	write(t, dir, "docs/old.md", "old\n")
	write(t, dir, "docs/both.md", "both\n")
	write(t, dir, "docs/hosting/server.md", "line 1\nline 2\n\x00bin")
	write(t, dir, "docker/app.yml", "services:\n  app:\n")
	write(t, dir, "Dockerfile", "FROM php:8.3\n")
	write(t, dir, "kept.log", "log\n")
	git(t, dir, "add", "-f", ".gitignore", "docs", "docker", "Dockerfile", "kept.log")
	git(t, dir, "commit", "-qm", "docs and docker")
	mem := fakeServer(t, atBase())
	if out, errOut, code := run(t, dir, "push", "--yes", "--delete"); code != 0 {
		t.Fatalf("first push: %d\n%s\n%s", code, out, errOut)
	}
	mem.Put("/www/docs/both.md", "both\n") // .gitignore keeps the push from uploading it
	mem.Put("/www/kept.log", "log\n")
	for p, s := range serverOnly {
		mem.Put(p, s)
	}

	write(t, dir, "docs/setup.md", "setup 2\n")
	git(t, dir, "rm", "-q", "docs/old.md")
	git(t, dir, "commit", "-qam", "more docs")
	cfg := readLocal(t, dir, ".hoist/config.toml")
	if env != "staging" {
		cfg = strings.Replace(cfg, "env = \"staging\"\n", "", 1)
	}
	write(t, dir, ".hoist/config.toml", cfg+ignoreInternal)
	return dir, mem
}

// serverOnly are files the ignore patterns cover and git never had.
var serverOnly = map[string]string{"/www/.env": "APP_KEY=x", "/www/docs/uploads/scan.pdf": "pdf", "/www/docs/notes.txt": "n", "/www/var/cache.php": "c"}

// ignoredCopies are the files from git the target ignores, as the first push left them.
var ignoredCopies = map[string]string{"/www/docs/setup.md": "setup 1\n", "/www/docs/both.md": "both\n", "/www/docs/hosting/server.md": "line 1\nline 2\n\x00bin",
	"/www/docker/app.yml": "services:\n  app:\n", "/www/Dockerfile": "FROM php:8.3\n"}

func snapshotOf(mem *remotetest.Mem) map[string]string {
	out := map[string]string{}
	for _, p := range mem.Paths() {
		if !strings.Contains(p, "/.hoist/") {
			out[p], _ = mem.Get(p)
		}
	}
	return out
}

// sameServer compares the site's files with a snapshot.
func sameServer(t *testing.T, mem *remotetest.Mem, want map[string]string) {
	t.Helper()
	if got := snapshotOf(mem); !maps.Equal(got, want) {
		t.Errorf("server files differ:\n got %q\nwant %q", slices.Sorted(maps.Keys(got)), slices.Sorted(maps.Keys(want)))
	}
}

func TestVerifyExtraListsIgnoredCopies(t *testing.T) {
	t.Parallel()
	dir, mem := internalDocs(t, "staging")
	before := snapshotOf(mem)
	out, _, code := run(t, dir, "verify", "--extra")
	for _, want := range []string{"ignored, still on the server  docs/setup.md  (8 B)", "docs/old.md  (4 B, no longer in git)", "Dockerfile", "docker/app.yml",
		"6 ignored files from git still there", "no extra files on the server", "hoist clean --ignored"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q", want)
		}
	}
	for _, not := range []string{".env", "scan.pdf", "notes.txt", "kept.log"} {
		if strings.Contains(out, not) {
			t.Errorf("git does not know %s, or only .gitignore excludes it", not)
		}
	}
	if code != 0 {
		t.Errorf("ignored files are no mismatch: %d", code)
	}
	if t.Failed() {
		t.Log(out)
	}

	out, _, code = run(t, dir, "verify", "--extra", "--json", filepath.Join(dir, "docker"))
	var v struct {
		Result  string `json:"result"`
		Ignored []struct {
			Path, Status string
			RemoteSize   int64 `json:"remote_size"`
			Gone         bool
		} `json:"ignored"`
	}
	if err := json.Unmarshal([]byte(out), &v); err != nil || code != 0 || v.Result != "match" || len(v.Ignored) != 1 || v.Ignored[0].Path != "docker/app.yml" ||
		v.Ignored[0].Status != "ignored" || v.Ignored[0].RemoteSize != 17 {
		t.Errorf("json: %v, code %d\n%s", err, code, out)
	}
	sameServer(t, mem, before)
}
