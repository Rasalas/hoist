//go:build integration

package cmd

import (
	"bytes"
	"context"
	"fmt"
	"path"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/rasalas/hoist/internal/remote"
	"github.com/rasalas/hoist/internal/remote/testservers"
)

// releaseProject is a project with a release target on the SSH container.
func releaseProject(t *testing.T, root, extra string) string {
	t.Helper()
	dir := t.TempDir()
	git(t, dir, "init", "-q", "-b", "main")
	write(t, dir, "index.php", "v1")
	write(t, dir, "lib/a.php", "a")
	write(t, dir, "storage/app/keep.txt", "kept\n")
	git(t, dir, "add", "-A")
	git(t, dir, "commit", "-qm", "base")
	s := testservers.SSH
	write(t, dir, ".hoist/config.toml", fmt.Sprintf("[targets.it]\nprotocol = \"ssh\"\nhost = \"localhost\"\nport = %d\nuser = %q\nremote_root = %q\n"+
		"password = \"env:HOIST_IT_PASSWORD\"\nenv = \"staging\"\nstrategy = \"releases\"\nshared = [\".env\", \"storage/\"]\nkeep_releases = 2\n%s",
		s.Port, testservers.User, root, extra))
	setenv(t, "HOIST_IT_PASSWORD", testservers.Password)
	setenv(t, "SSH_AUTH_SOCK", "")
	return dir
}

func TestReleasesOnSSH(t *testing.T) {
	s := testservers.SSH
	root := testservers.Root(t)
	tasks := func(before, after string) string {
		return fmt.Sprintf("[targets.it.tasks]\nbefore_switch = [\"check\"]\nafter_switch = [\"warm\"]\n[tasks.check]\nrun = %q\n[tasks.warm]\nrun = %q\n", before, after)
	}
	dir := releaseProject(t, root, tasks("test -f index.php && test -f .env", "cat .env"))
	c := s.Dial(t, root)
	sc, ok := remote.AsShell(c)
	if !ok {
		t.Fatal("no shell on the ssh container")
	}
	ctx := context.Background()
	get := func(p string) string {
		t.Helper()
		var b bytes.Buffer
		if err := c.Download(ctx, root+"/"+p, &b, 0); err != nil {
			t.Fatalf("download %s: %v", p, err)
		}
		return b.String()
	}
	current := func() string {
		l, err := sc.ReadLink(ctx, root+"/current")
		if err != nil {
			return ""
		}
		return strings.TrimPrefix(l, "releases/")
	}
	releases := func() []string {
		es, _ := c.List(ctx, root+"/releases")
		var ids []string
		for _, e := range es {
			ids = append(ids, e.Name)
		}
		slices.Sort(ids)
		return ids
	}
	clock := time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)
	push := func(want int, args ...string) string {
		t.Helper()
		clock = clock.Add(time.Minute)
		at := clock
		testRuntime(t).Now = func() time.Time { return at }
		out, errOut, code := run(t, dir, append([]string{"push", "--yes", "--trust-host-key"}, args...)...)
		if code != want {
			t.Fatalf("push %v: exit %d, want %d\n%s\n%s", args, code, want, out, errOut)
		}
		return out + errOut
	}

	// The shared .env is missing: nothing is uploaded.
	if out := push(2); !strings.Contains(out, "hoist edit .env --from") || current() != "" {
		t.Fatalf("missing shared file:\n%s", out)
	}
	if err := c.MkdirAll(ctx, root+"/shared"); err != nil {
		t.Fatal(err)
	}
	if err := c.Upload(ctx, strings.NewReader("APP_KEY=it"), root+"/shared/.env"); err != nil {
		t.Fatal(err)
	}

	// First release: full upload, shared links, tasks in the release folder.
	out := push(0)
	first := current()
	if first == "" || get("current/index.php") != "v1" || get("current/.env") != "APP_KEY=it" || !strings.Contains(out, "APP_KEY=it") {
		t.Fatalf("first release %q:\n%s", first, out)
	}
	if get("shared/storage/app/keep.txt") != "kept\n" {
		t.Error("storage/ was not seeded into shared/")
	}

	// Second release: a delta on a copy of the first.
	commitChange(t, dir, "index.php", "v2")
	push(0)
	second := current()
	if second == first || get("current/index.php") != "v2" || get("current/lib/a.php") != "a" || get("releases/"+first+"/index.php") != "v1" {
		t.Fatalf("second release %s", second)
	}

	// A hot edit on the server blocks the next push; --force replaces it.
	if err := c.Upload(ctx, strings.NewReader("hot"), root+"/current/lib/a.php"); err != nil {
		t.Fatal(err)
	}
	commitChange(t, dir, "index.php", "v3")
	if out := push(3); current() != second || !strings.Contains(out, "lib/a.php") {
		t.Fatalf("hot edit:\n%s", out)
	}
	push(0, "--force")
	third := current()
	if get("current/lib/a.php") != "a" || get("current/index.php") != "v3" {
		t.Error("--force did not replace the hot edit")
	}
	if ids := releases(); len(ids) != 2 || ids[0] != second || ids[1] != third {
		t.Errorf("keep_releases = 2 left %v", ids)
	}

	// before_switch fails: the new release is removed, the live one stays.
	write(t, dir, ".hoist/config.toml", strings.Replace(readFile(t, dir, ".hoist/config.toml"), "test -f index.php && test -f .env", "exit 7", 1))
	commitChange(t, dir, "index.php", "v4")
	if out := push(1); current() != third || len(releases()) != 2 || !strings.Contains(out, "check failed") {
		t.Fatalf("before_switch failure:\n%s\nreleases %v", out, releases())
	}

	// after_switch fails: the release is live, exit 4.
	write(t, dir, ".hoist/config.toml", strings.Replace(readFile(t, dir, ".hoist/config.toml"), "exit 7", "true", 1))
	write(t, dir, ".hoist/config.toml", strings.Replace(readFile(t, dir, ".hoist/config.toml"), "cat .env", "echo broken; exit 3", 1))
	out = push(4)
	fourth := current()
	if fourth == third || get("current/index.php") != "v4" || !strings.Contains(out, "broken") {
		t.Fatalf("after_switch failure:\n%s", out)
	}

	// Rollback switches back to the release before it.
	out, errOut, code := run(t, dir, "rollback", "--yes", "--trust-host-key")
	if code != 0 || current() != third || get("current/index.php") != "v3" {
		t.Fatalf("rollback: exit %d\n%s\n%s", code, out, errOut)
	}
}

// TestReleaseCommandsOnSSH runs the other commands against a release target.
func TestReleaseCommandsOnSSH(t *testing.T) {
	s := testservers.SSH
	root := testservers.Root(t)
	docroot := strings.Replace(root, "www/it-", "html-it-", 1)
	dir := releaseProject(t, root, fmt.Sprintf("docroot = \"~/%s\"\n[tasks.hello]\nrun = \"echo hi-$HOIST_RELEASE_ID; pwd\"\n[tasks.bad]\nrun = \"echo nope; exit 3\"\n", docroot))
	write(t, dir, ".env.example", "APP_KEY=\n")
	c := s.Dial(t, "")
	sc, _ := remote.AsShell(c)
	ctx := context.Background()
	get := func(p string) string {
		t.Helper()
		var b bytes.Buffer
		if err := c.Download(ctx, p, &b, 0); err != nil {
			t.Fatalf("download %s: %v", p, err)
		}
		return b.String()
	}
	if err := c.MkdirAll(ctx, docroot); err != nil {
		t.Fatal(err)
	}
	if err := c.Upload(ctx, strings.NewReader("old site"), docroot+"/index.html"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = sc.Exec(context.Background(), "rm -rf -- "+remote.ShellQuote(docroot)+" "+remote.ShellQuote(docroot)+".hoist-old-*", remote.ExecOptions{})
	})
	must := func(want int, args ...string) string {
		t.Helper()
		out, errOut, code := run(t, dir, append([]string{"--plain"}, append(args, "--trust-host-key")...)...)
		if code != want {
			t.Fatalf("%v: exit %d, want %d\n%s\n%s", args, code, want, out, errOut)
		}
		return out + errOut
	}

	// edit --from creates the missing shared .env, then the first push works.
	editEnv(t, `sed -i.bak 's/APP_KEY=/APP_KEY=it/' "$1"; rm -f "$1.bak"`)
	must(0, "edit", ".env", "--from", ".env.example", "--yes")
	rt := testRuntime(t)
	rt.StdinTTY, rt.StdoutTTY = false, false
	if got := get(root + "/shared/.env"); got != "APP_KEY=it\n" {
		t.Fatalf("shared .env = %q", got)
	}
	must(0, "push", "--yes")
	l, _ := sc.ReadLink(ctx, root+"/current")
	id := strings.TrimPrefix(l, "releases/")

	if out := must(0, "verify"); !strings.Contains(out, "release "+id) {
		t.Errorf("verify:\n%s", out)
	}
	if out := must(0, "task", "run", "hello", "--yes"); !strings.Contains(out, "hi-"+id) || !strings.Contains(out, root+"/releases/"+id) {
		t.Errorf("task run:\n%s", out)
	}
	if out := must(4, "task", "run", "bad", "--yes"); !strings.Contains(out, "nope") {
		t.Errorf("failing task:\n%s", out)
	}

	// backup and restore of shared/.
	out := must(0, "backup")
	snap := regexp.MustCompile(`\d{8}T\d{6}Z-it\S*`).FindString(out)
	if err := c.Upload(ctx, strings.NewReader("broken"), root+"/shared/.env"); err != nil {
		t.Fatal(err)
	}
	must(0, "restore", snap, "--yes")
	if got := get(root + "/shared/.env"); got != "APP_KEY=it\n" {
		t.Errorf("restored .env = %q", got)
	}

	// docroot: the folder becomes a link to the live release, rollback puts it back.
	out = must(0, "docroot", "--yes")
	if l, err := sc.ReadLink(ctx, docroot); err != nil || l != root+"/current" || get(docroot+"/index.php") != "v1" {
		t.Fatalf("docroot link %q %v\n%s", l, err, out)
	}
	backup := regexp.MustCompile(`undo with hoist rollback (\S+)`).FindStringSubmatch(out)
	if backup == nil {
		t.Fatalf("no backup id:\n%s", out)
	}
	must(0, "rollback", backup[1], "--yes")
	if _, err := sc.ReadLink(ctx, docroot); err == nil || get(docroot+"/index.html") != "old site" {
		t.Errorf("docroot not restored")
	}

	// docroot --remove-old: index.php matches the release by checksum, index.html is found nowhere else.
	if err := c.Upload(ctx, strings.NewReader("v1"), docroot+"/index.php"); err != nil {
		t.Fatal(err)
	}
	must(0, "docroot", "--yes")
	aside := ""
	es, _ := c.List(ctx, path.Dir(docroot))
	for _, e := range es {
		if strings.HasPrefix(e.Name, path.Base(docroot)+".hoist-old-") {
			aside = e.Name
		}
	}
	must(2, "docroot", "--remove-old")
	typing(t)
	if out := must(3, "docroot", "--remove-old"); !strings.Contains(out, "1 file in neither release") || !strings.Contains(out, "index.html") || strings.Contains(out, "index.php") {
		t.Errorf("loss check:\n%s", out)
	}
	typing(t, aside)
	must(0, "docroot", "--remove-old", "--force")
	if _, err := c.Stat(ctx, path.Dir(docroot)+"/"+aside); err == nil {
		t.Errorf("%s still there", aside)
	}
	if l, err := sc.ReadLink(ctx, docroot); err != nil || l != root+"/current" {
		t.Errorf("docroot link %q %v", l, err)
	}
}
