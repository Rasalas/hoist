package cmd

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"maps"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/rasalas/hoist/internal/app"
	"github.com/rasalas/hoist/internal/remote"
	"github.com/rasalas/hoist/internal/remote/remotetest"
	"github.com/rasalas/hoist/internal/ui/presenter"
)

func TestCleanIgnoredRemovesAndRollbackRestores(t *testing.T) {
	t.Parallel()
	dir, mem := internalDocs(t, "staging")
	before, marker := snapshotOf(mem), mustGet(t, mem, "/www/.hoist/deployed.json")
	_, _, statusBefore := run(t, dir, "status")

	out, errOut, code := run(t, dir, "clean", "--ignored", "-n")
	if code != 0 || !strings.Contains(out, "Dry run") || !strings.Contains(out, "2 other files there match") {
		t.Errorf("dry run: %d\n%s%s", code, out, errOut)
	}
	sameServer(t, mem, before)

	out, errOut, code = run(t, dir, "clean", "--ignored", "--yes")
	if code != 0 || !strings.Contains(out, "5 deleted") || !strings.Contains(out, "2 empty folders removed") || !strings.Contains(out, "undo with hoist rollback") {
		t.Fatalf("clean: %d\n%s%s", code, out, errOut)
	}
	want := maps.Clone(before)
	for p := range ignoredCopies {
		if before[p] != ignoredCopies[p] {
			t.Fatalf("the fixture lacks %s", p)
		}
		delete(want, p)
	}
	sameServer(t, mem, want) // docs/old.md is no longer in git: only a person removes it
	if mem.Dirs["/www/docker"] || mem.Dirs["/www/docs/hosting"] || !mem.Dirs["/www/docs"] {
		t.Errorf("only empty folders go: %v", mem.Dirs)
	}
	if got := mustGet(t, mem, "/www/.hoist/deployed.json"); got != marker {
		t.Errorf("the marker moved:\n%s", got)
	}

	// Nothing else notices.
	if _, _, code := run(t, dir, "status"); code != statusBefore {
		t.Errorf("status: %d, before %d", code, statusBefore)
	}
	if out, _, code := run(t, dir, "verify"); code != 0 {
		t.Errorf("verify: %d\n%s", code, out)
	}
	if out, _, code := run(t, dir, "clean", "--ignored", "--yes"); code != 0 || !strings.Contains(out, "needs a person") {
		t.Errorf("again: %d\n%s", code, out)
	}
	sameServer(t, mem, want)

	out, errOut, code = run(t, dir, "rollback", "--yes")
	if code != 0 || !strings.Contains(out, "5 uploaded") {
		t.Fatalf("rollback: %d\n%s%s", code, out, errOut)
	}
	sameServer(t, mem, before)
	if got := mustGet(t, mem, "/www/.hoist/deployed.json"); got != marker {
		t.Errorf("the rollback changed the marker:\n%s", got)
	}

	// A push still leaves them alone.
	commitChange(t, dir, "index.php", "v3")
	if out, errOut, code := run(t, dir, "push", "--yes", "--delete"); code != 0 {
		t.Fatalf("push: %d\n%s%s", code, out, errOut)
	}
	before["/www/index.php"] = "v3"
	sameServer(t, mem, before)
}

func TestCleanIgnoredOnLiveNeedsAPlan(t *testing.T) {
	t.Parallel()
	dir, mem := internalDocs(t, "live")
	before := snapshotOf(mem)
	for _, args := range [][]string{{"clean", "--ignored"}, {"clean", "--ignored", "--yes"}} {
		out, errOut, code := run(t, dir, args...)
		if code != 2 || !strings.Contains(out+errOut, "hoist clean --ignored --plan") {
			t.Errorf("%v: %d\n%s%s", args, code, out, errOut)
		}
	}
	plan := func(args ...string) string {
		t.Helper()
		out, errOut, code := run(t, dir, append([]string{"clean", "--ignored", "--plan", "--json"}, args...)...)
		var v struct {
			Command, Result string
			Plan            struct{ ID string }
			Deletes         []struct {
				Path          string
				Ignored, Gone bool
			}
		}
		if err := json.Unmarshal([]byte(out), &v); err != nil || code != 0 || v.Command != "clean" || v.Result != "planned" || v.Plan.ID == "" {
			t.Fatalf("plan: %v, %d\n%s%s", err, code, out, errOut)
		}
		for _, d := range v.Deletes {
			if !d.Ignored || d.Gone != (d.Path == "docs/old.md") {
				t.Errorf("delete %+v", d)
			}
		}
		return v.Plan.ID
	}
	sameServer(t, mem, before)

	// A file that vanished since the plan is a change on the server.
	id := plan("docker", "docs/setup.md")
	_ = mem.Remove(context.Background(), "/www/docker/app.yml")
	if out, _, code := run(t, dir, "clean", "--apply", id); code != 3 || !strings.Contains(out, "no longer there: docker/app.yml") {
		t.Errorf("vanished: %d\n%s", code, out)
	}
	mem.Put("/www/docker/app.yml", ignoredCopies["/www/docker/app.yml"])
	sameServer(t, mem, before)

	// Another commit or other patterns make the plan stale.
	cfg := readLocal(t, dir, ".hoist/config.toml")
	write(t, dir, ".hoist/config.toml", strings.Replace(cfg, "\"/docker/\", ", "", 1))
	if _, errOut, code := run(t, dir, "clean", "--apply", id); code != 2 || !strings.Contains(errOut, "ignore rules") {
		t.Errorf("other patterns: %d\n%s", code, errOut)
	}
	write(t, dir, ".hoist/config.toml", cfg)

	if _, errOut, code := run(t, dir, "clean", "--apply", id, "--force"); code != 2 {
		t.Errorf("--force with --apply: %d\n%s", code, errOut)
	}
	if out, errOut, code := run(t, dir, "clean", "--apply", id); code != 0 || !strings.Contains(out, "2 deleted") {
		t.Fatalf("apply: %d\n%s%s", code, out, errOut)
	}
	delete(before, "/www/docker/app.yml")
	delete(before, "/www/docs/setup.md")
	sameServer(t, mem, before)

	// With every file the plan leaves docs/old.md, and cannot run twice.
	id = plan()
	if out, errOut, code := run(t, dir, "clean", "--ignored", "--apply", id); code != 0 {
		t.Fatalf("apply: %d\n%s%s", code, out, errOut)
	}
	for p := range ignoredCopies {
		delete(before, p)
	}
	sameServer(t, mem, before)
	if _, _, code := run(t, dir, "clean", "--apply", id); code != 2 {
		t.Errorf("applied twice: %d", code)
	}
	id = ""
	commitChange(t, dir, "docs/setup.md", "setup 3\n")
	mem.Put("/www/docs/setup.md", "setup 1\n")
	id = plan("docs/setup.md")
	commitChange(t, dir, "index.php", "v3")
	if _, errOut, code := run(t, dir, "clean", "--apply", id); code != 2 || !strings.Contains(errOut, "HEAD moved") {
		t.Errorf("HEAD moved: %d\n%s", code, errOut)
	}
}

func TestCleanIgnoredStopsForEditsOnTheServer(t *testing.T) {
	t.Parallel()
	dir, mem := internalDocs(t, "staging")
	mem.Put("/www/docs/setup.md", "setup 1\nedited on the server\n")
	mem.Put("/www/docker/app.yml", "services:\r\n  app:\r\n") // other line endings are no edit
	before := snapshotOf(mem)
	out, errOut, code := run(t, dir, "clean", "--ignored", "--yes", "--show-diff")
	if code != 3 || !strings.Contains(out+errOut, "docs/setup.md  no commit has this content") || !strings.Contains(out, "edited on the server") ||
		strings.Contains(out+errOut, "app.yml  no commit") {
		t.Errorf("edited: %d\n%s%s", code, out, errOut)
	}
	if _, _, code = run(t, dir, "clean", "--ignored", "--plan"); code != 3 {
		t.Errorf("--plan: %d", code)
	}
	sameServer(t, mem, before)
	if out, _, code := run(t, dir, "clean", "--ignored", "--yes", "docker", "Dockerfile"); code != 0 || !strings.Contains(out, "2 deleted") {
		t.Errorf("other paths: %d\n%s", code, out)
	}
	delete(before, "/www/docker/app.yml")
	delete(before, "/www/Dockerfile")
	sameServer(t, mem, before)
	if out, _, code := run(t, dir, "clean", "--ignored", "--yes", "--force"); code != 0 {
		t.Errorf("--force: %d\n%s", code, out)
	}
	if out, errOut, code := run(t, dir, "rollback", "--yes"); code != 0 {
		t.Fatalf("rollback: %d\n%s%s", code, out, errOut)
	}
	sameServer(t, mem, before) // the edit is back
}

// picker selects deletes by path in the review.
type picker struct {
	app.Interactor
	want map[string]bool
	seen *app.Review
}

func (p picker) Review(_ context.Context, r app.Review) (app.Selection, bool, error) {
	*p.seen = r
	sel := app.Selection{Files: []bool{}, Deletes: make([]bool, len(r.Plan.Deletes))}
	for i, d := range r.Plan.Deletes {
		sel.Deletes[i] = p.want[d.Path]
	}
	return sel, true, nil
}

func TestCleanIgnoredReview(t *testing.T) {
	t.Parallel()
	dir, mem := internalDocs(t, "live")
	mem.Put("/www/docs/setup.md", "edited\n") // deselected, so its edit blocks nothing
	want := snapshotOf(mem)
	var out bytes.Buffer
	rt := *testRuntime(t)
	rt.Stdout, rt.Stderr, rt.Dir = &out, &out, dir
	o, ix := presenter.New(&rt, presenter.Options{})
	var seen app.Review
	a := &app.App{RT: &rt, Out: o, Ask: picker{ix, map[string]bool{"docs/old.md": true, "Dockerfile": true}, &seen}}
	if err := a.Clean(context.Background(), app.CleanOptions{Ignored: true}); err != nil {
		t.Fatalf("%v\n%s", err, out.String())
	}
	off := []string{}
	for _, d := range seen.Plan.Deletes {
		if d.Off {
			off = append(off, d.Path)
		}
	}
	if !slices.Equal(off, []string{"docs/old.md"}) || seen.Verb != "Remove" || seen.Ask(0, 2, 0) != "Remove 2 ignored files on web?" {
		t.Errorf("review: off %v, verb %q, question %q", off, seen.Verb, seen.Ask(0, 2, 0))
	}
	if c := seen.Card(app.Selection{Files: []bool{}, Deletes: make([]bool, len(seen.Plan.Deletes))}); !slices.Contains(c.Meta, "0 of 6 files") {
		t.Errorf("card: %q", c.Meta)
	}
	delete(want, "/www/docs/old.md")
	delete(want, "/www/Dockerfile")
	sameServer(t, mem, want)
	if !strings.Contains(out.String(), "no longer in git: removed only if selected on its own row") {
		t.Errorf("output:\n%s", out.String())
	}
}

func TestCleanIgnoredRechecksBeforeDeleting(t *testing.T) {
	t.Parallel()
	dir, mem := internalDocs(t, "staging")
	id := savedIgnoredPlan(t, dir)
	reads := 0
	fakeServerClient(t, &remotetest.Faults{Client: mem, OnDownload: func(p string) error {
		if strings.HasSuffix(p, "/docs/both.md") {
			if reads++; reads == 1 {
				// Somebody saves a file after the inspection listed and read it.
				defer mem.Put("/www/Dockerfile", "FROM php:8.4\n")
			}
		}
		return nil
	}})
	before := snapshotOf(mem)
	before["/www/Dockerfile"] = "FROM php:8.4\n"
	out, errOut, code := run(t, dir, "clean", "--apply", id)
	if code != 3 {
		t.Errorf("code %d\n%s%s", code, out, errOut)
	}
	sameServer(t, mem, before)
}

func savedIgnoredPlan(t *testing.T, dir string) string {
	t.Helper()
	out, errOut, code := run(t, dir, "clean", "--ignored", "--plan", "--json")
	var v struct{ Plan struct{ ID string } }
	if err := json.Unmarshal([]byte(out), &v); err != nil || code != 0 {
		t.Fatalf("plan: %v, %d\n%s%s", err, code, out, errOut)
	}
	return v.Plan.ID
}

func TestCleanIgnoredMassDelete(t *testing.T) {
	t.Parallel()
	dir, mem := internalDocs(t, "staging")
	write(t, dir, ".hoist/config.toml", readLocal(t, dir, ".hoist/config.toml")+"max_deletes = 3\n")
	before := snapshotOf(mem)
	out, errOut, code := run(t, dir, "clean", "--ignored", "--yes")
	if code != 2 || !strings.Contains(errOut+out, "ignore pattern that matches more than it should") {
		t.Errorf("over the limit: %d\n%s%s", code, out, errOut)
	}
	sameServer(t, mem, before)
	if out, _, code := run(t, dir, "clean", "--ignored", "--yes", "--allow-mass-delete"); code != 0 {
		t.Errorf("allowed: %d\n%s", code, out)
	}
}

func TestCleanIgnoredUsage(t *testing.T) {
	t.Parallel()
	dir := project(t, "staging")
	testRuntime(t).Dial = func(context.Context, remote.Options) (remote.Client, error) {
		return nil, errors.New("no connection needed")
	}
	if out, _, code := run(t, dir, "clean", "--ignored", "--yes"); code != 0 || !strings.Contains(out, "has no ignore patterns") {
		t.Errorf("no patterns: %d\n%s", code, out)
	}
	write(t, dir, ".hoist/config.toml", readLocal(t, dir, ".hoist/config.toml")+ignoreInternal)
	for _, args := range [][]string{{"clean", "--force"}, {"clean", "--json"}, {"clean", "a", "b"}, {"clean", "--ignored", "--prune"},
		{"clean", "--ignored", "--plan", "-n"}, {"clean", "--ignored", "../x"}} {
		if _, _, code := run(t, dir, args...); code != 2 {
			t.Errorf("%v: %d", args, code)
		}
	}
}

// Files a push uploaded uncommitted leave the marker's list when they go.
func TestCleanIgnoredForgetsUncommittedUploads(t *testing.T) {
	t.Parallel()
	dir := project(t, "staging")
	commitChange(t, dir, "docs/setup.md", "setup\n")
	mem := fakeServer(t, atBase())
	write(t, dir, "docs/setup.md", "setup, not committed\n")
	write(t, dir, "wip.php", "wip")
	if out, errOut, code := run(t, dir, "push", "-u", "--yes", "--delete"); code != 0 {
		t.Fatalf("push: %d\n%s%s", code, out, errOut)
	}
	first := marker(t, mem)
	git(t, dir, "checkout", "docs/setup.md")
	write(t, dir, ".hoist/config.toml", readLocal(t, dir, ".hoist/config.toml")+ignoreInternal)
	if out, errOut, code := run(t, dir, "clean", "--ignored", "--yes"); code != 0 {
		t.Fatalf("clean: %d\n%s%s", code, out, errOut)
	}
	m := marker(t, mem)
	if _, ok := mem.Get("/www/docs/setup.md"); ok || m.Commit != first.Commit || !m.DeployedAt.Equal(first.DeployedAt) || !slices.Contains(m.Overlay, "wip.php") || slices.Contains(m.Overlay, "docs/setup.md") {
		t.Errorf("marker %+v, before %+v", m, first)
	}
	if out, errOut, code := run(t, dir, "rollback", "--yes"); code != 0 || mustGet(t, mem, "/www/docs/setup.md") != "setup, not committed\n" {
		t.Errorf("rollback: %d\n%s%s", code, out, errOut)
	}
	if got := marker(t, mem); !slices.Equal(got.Overlay, first.Overlay) {
		t.Errorf("overlay after the rollback: %v, want %v", got.Overlay, first.Overlay)
	}
}

func TestCleanIgnoredOnReleases(t *testing.T) {
	t.Parallel()
	dir := sshProject(t, "keep_releases = 5\n")
	commitChange(t, dir, "docs/setup.md", "setup\n")
	mem, _ := releaseServer(t, nil)
	if out, errOut, code := run(t, dir, "push", "--yes"); code != 0 {
		t.Fatalf("first push: %d\n%s%s", code, out, errOut)
	}
	first := currentRelease(t, mem)
	write(t, dir, ".hoist/config.toml", readLocal(t, dir, ".hoist/config.toml")+"ignore = [\"/docs/\"]\n")

	if out, _, code := run(t, dir, "verify", "--extra"); code != 0 || !strings.Contains(out, "1 ignored file from git still there") || !strings.Contains(out, "next hoist push builds a release without them") {
		t.Errorf("verify: %d\n%s", code, out)
	}
	out, errOut, code := run(t, dir, "clean", "--ignored", "--yes")
	if code != 2 || !strings.Contains(out+errOut, "docs/setup.md") || !strings.Contains(out+errOut, "the next hoist push builds a release without them") {
		t.Errorf("live release: %d\n%s%s", code, out, errOut)
	}
	if _, _, code := run(t, dir, "clean", "--ignored", "-n"); code != 0 {
		t.Errorf("dry run: %d", code)
	}
	mustGet(t, mem.Mem, "/www/releases/"+first+"/docs/setup.md")

	// The same commit makes a new release: what is ignored counts as a change.
	// Release names count seconds, and a fast run pushes twice in one.
	testRuntime(t).Now = func() time.Time { return time.Now().Add(time.Minute) }
	if out, errOut, code := run(t, dir, "push", "--yes"); code != 0 || currentRelease(t, mem) == first {
		t.Fatalf("push: %d\n%s%s", code, out, errOut)
	}
	if _, ok := mem.Get("/www/releases/" + currentRelease(t, mem) + "/docs/setup.md"); ok {
		t.Error("the new release holds docs/setup.md")
	}
	if out, _, code := run(t, dir, "clean", "--ignored"); code != 0 || !strings.Contains(out, "1 older release still holds ignored files") {
		t.Errorf("old release: %d\n%s", code, out)
	}
}

// hoist deploys docs/a.md and ignores Docs/a.md; only the second one goes.
func TestCleanIgnoredKeepsTheDeployedCase(t *testing.T) {
	t.Parallel()
	dir := project(t, "staging")
	// Through the index, so the test runs on disks that fold case too.
	write(t, dir, "blob", "same\n")
	c := exec.Command("git", "hash-object", "-w", "--no-filters", "blob")
	c.Dir = dir
	id, err := c.Output()
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"Docs/a.md", "docs/a.md"} {
		git(t, dir, "update-index", "--add", "--cacheinfo", "100644,"+strings.TrimSpace(string(id))+","+p)
	}
	git(t, dir, "commit", "-qm", "both cases")
	write(t, dir, ".hoist/config.toml", readLocal(t, dir, ".hoist/config.toml")+"ignore = [\"/Docs/\"]\n")
	mem := fakeServer(t, map[string]string{"/www/index.php": "v2", "/www/docs/a.md": "same\n"})
	if out, _, code := run(t, dir, "clean", "--ignored", "--yes"); code != 0 || !strings.Contains(out, "Nothing to remove") {
		t.Errorf("only the deployed one is there: %d\n%s", code, out)
	}
	mem.Put("/www/Docs/a.md", "same\n")
	if out, _, code := run(t, dir, "clean", "--ignored", "--yes"); code != 0 || !strings.Contains(out, "1 deleted") {
		t.Errorf("both are there: %d\n%s", code, out)
	}
	sameServer(t, mem, map[string]string{"/www/index.php": "v2", "/www/docs/a.md": "same\n"})
}

// The project is a folder of the repository and deploys its public/ folder.
func TestCleanIgnoredWithANestedLocalRoot(t *testing.T) {
	t.Parallel()
	repo := t.TempDir()
	git(t, repo, "init", "-q", "-b", "main")
	for _, p := range []string{"docs/a.md", "shop/docs/a.md", "shop/public/docs/a.md", "shop/public/docs/gone.md", "shop/public/index.php"} {
		write(t, repo, p, p)
	}
	git(t, repo, "add", "-A")
	git(t, repo, "commit", "-qm", "base")
	git(t, repo, "rm", "-q", "shop/public/docs/gone.md")
	git(t, repo, "commit", "-qm", "drop one")
	dir := filepath.Join(repo, "shop")
	write(t, dir, ".hoist/config.toml", "[targets.web]\nenv = \"staging\"\nprotocol = \"sftp\"\nhost = \"deploy.example.invalid\"\nuser = \"u\"\n"+
		"remote_root = \"/www\"\nlocal_root = \"public\"\nignore = [\"/docs/\"]\n")
	mem := fakeServer(t, map[string]string{"/www/index.php": "shop/public/index.php", "/www/docs/a.md": "shop/public/docs/a.md",
		"/www/docs/gone.md": "shop/public/docs/gone.md", "/www/shop/docs/a.md": "not ours"})
	if out, errOut, code := run(t, dir, "clean", "--ignored", "--yes"); code != 0 || !strings.Contains(out, "docs/gone.md") {
		t.Fatalf("clean: %d\n%s%s", code, out, errOut)
	}
	sameServer(t, mem, map[string]string{"/www/index.php": "shop/public/index.php", "/www/docs/gone.md": "shop/public/docs/gone.md", "/www/shop/docs/a.md": "not ours"})
}
