package cmd

import (
	"flag"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"
)

// go test ./cmd -run Audience -update rewrites testdata/audience.
var updateAudience = flag.Bool("update", false, "rewrite the audience golden files")

var (
	reTime   = regexp.MustCompile(`\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(\.\d+)?(Z|[+-]\d{2}:\d{2})`)
	reLocal  = regexp.MustCompile(`\d{4}-\d{2}-\d{2} \d{2}:\d{2}( UTC)?`)
	reID     = regexp.MustCompile(`\d{8}T\d{6}Z`)
	reSHA    = regexp.MustCompile(`\b[0-9a-f]{7,40}\b`)
	reTook   = regexp.MustCompile(`in \d+(\.\d+)?(ms|s|m)\b`)
	reTookJS = regexp.MustCompile(`"(took|took_ms|duration)": [0-9.]+`)
	reDate   = regexp.MustCompile(`\b\d{4}-\d{2}-\d{2}\b`)
	reDup    = regexp.MustCompile(`(<id>-web)-\d+\b`) // a second backup in the same second
	reStep   = regexp.MustCompile(`(?m)  \d+(\.\d+)?(ms|s|m\d+s)$`)
	reHeader = regexp.MustCompile(`(?m)^(hoist \w+\s+)\S+ \|`)
	reVer    = regexp.MustCompile(`"hoist_version": "[^"]*"`)
)

// normalize replaces what differs between runs: folders, commits, times.
func normalize(s, dir string) string {
	if real, err := filepath.EvalSymlinks(dir); err == nil {
		s = strings.ReplaceAll(s, real, "<dir>")
	}
	s = strings.ReplaceAll(s, dir, "<dir>")
	s = reTime.ReplaceAllString(s, "<time>")
	s = reLocal.ReplaceAllString(s, "<time>")
	s = reDate.ReplaceAllString(s, "<date>")
	s = reHeader.ReplaceAllString(s, "$1<project> |")
	s = reVer.ReplaceAllString(s, `"hoist_version": "<version>"`)
	s = reID.ReplaceAllString(s, "<id>")
	s = reDup.ReplaceAllString(s, "$1")
	s = reSHA.ReplaceAllString(s, "<sha>")
	s = reTook.ReplaceAllString(s, "in <took>")
	s = reStep.ReplaceAllString(s, "  <took>")
	s = reTookJS.ReplaceAllString(s, `"$1": 0`)
	return s
}

func checkAudience(t *testing.T, name, got string) {
	t.Helper()
	p := filepath.Join("testdata", "audience", name)
	if *updateAudience {
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(p)
	if err != nil {
		t.Fatalf("%v (run go test ./cmd -run Audience -update)", err)
	}
	if string(want) != got {
		t.Errorf("%s differs (go test ./cmd -run Audience -update rewrites it):\n--- want\n%s\n--- got\n%s", name, want, got)
	}
}

// audienceRun runs hoist and returns stdout, then stderr, normalized.
func audienceRun(t *testing.T, dir string, args ...string) string {
	t.Helper()
	out, errOut, code := run(t, dir, args...)
	if errOut != "" && !strings.HasSuffix(errOut, "\n") {
		errOut += "\n"
	}
	return normalize("$ hoist "+strings.Join(args, " ")+"\n"+out+"--- stderr\n"+errOut+"--- exit "+strconv.Itoa(code)+"\n", dir)
}

func audienceProject(t *testing.T) string {
	t.Helper()
	testRuntime(t).Now = func() time.Time { return time.Date(2026, 12, 10, 9, 15, 0, 0, time.UTC) }
	setenv(t, "GITHUB_ACTOR", "alex") // the marker's user, instead of whoever runs the tests
	dir := project(t, "staging")
	write(t, dir, "css/site.css", "body{}")
	git(t, dir, "add", "css/site.css")
	git(t, dir, "commit", "-qm", "css")
	return dir
}

func TestAudiencePush(t *testing.T) {
	t.Parallel()
	for _, json := range []bool{false, true} {
		dir := audienceProject(t)
		fakeServer(t, atBase())
		args := []string{"push", "--yes", "--delete"}
		name := "push.plain.txt"
		if json {
			args, name = append(args, "--json"), "push.json.txt"
		}
		checkAudience(t, name, audienceRun(t, dir, args...))
	}
}

func TestAudienceStatus(t *testing.T) {
	t.Parallel()
	dir := audienceProject(t)
	fakeServer(t, atBase())
	checkAudience(t, "status.plain.txt", audienceRun(t, dir, "status"))
	checkAudience(t, "status.json.txt", audienceRun(t, dir, "status", "--json"))
	checkAudience(t, "status.porcelain.txt", audienceRun(t, dir, "status", "--porcelain"))
}

func TestAudienceVerify(t *testing.T) {
	t.Parallel()
	dir := audienceProject(t)
	files := atBase()
	files["/www/index.php"] = "v2"
	files["/www/extra.txt"] = "x"
	fakeServer(t, files)
	checkAudience(t, "verify.plain.txt", audienceRun(t, dir, "verify", "--extra"))
	checkAudience(t, "verify.json.txt", audienceRun(t, dir, "verify", "--extra", "--json"))
}

func TestAudienceVerifyLineEndings(t *testing.T) {
	t.Parallel()
	dir := audienceProject(t)
	write(t, dir, "shop/cart.php", "<?php\nreturn [];\n")
	write(t, dir, "shop/vat.php", "<?php\nreturn 19;\n")
	git(t, dir, "config", "core.autocrlf", "false")
	git(t, dir, "add", "shop")
	git(t, dir, "commit", "-qm", "shop")
	files := atBase()
	files["/www/index.php"], files["/www/css/site.css"] = "v2", "body{}"
	files["/www/shop/cart.php"], files["/www/shop/vat.php"] = "<?php\r\nreturn [];\r\n", "<?php\r\nreturn 19;\r\n"
	fakeServer(t, files)
	checkAudience(t, "verify-eol.plain.txt", audienceRun(t, dir, "verify")+audienceRun(t, dir, "verify", "--fast"))
	checkAudience(t, "verify-eol.json.txt", audienceRun(t, dir, "verify", "--json"))
}

// Internal files went live before the target ignored them: what verify finds,
// what clean --ignored removes and what it stops for.
func TestAudienceCleanIgnored(t *testing.T) {
	t.Parallel()
	dir := audienceProject(t)
	git(t, dir, "config", "core.autocrlf", "false")
	write(t, dir, "docs/setup.md", "# Setup\n")
	write(t, dir, "docs/hosting/server.md", "# Server\n")
	write(t, dir, "docs/faq.md", "# FAQ\n")
	write(t, dir, "docker/app.yml", "services:\n  app:\n")
	write(t, dir, "Dockerfile", "FROM php:8.3-apache\n")
	git(t, dir, "add", "docs", "docker", "Dockerfile")
	git(t, dir, "commit", "-qm", "docs and docker")
	mem := fakeServer(t, atBase())
	if _, errOut, code := run(t, dir, "push", "--yes", "--delete"); code != 0 {
		t.Fatal(errOut)
	}
	mem.Put("/www/docs/notes.txt", "from the customer")
	git(t, dir, "rm", "-q", "docs/faq.md")
	git(t, dir, "commit", "-qm", "drop the FAQ")
	write(t, dir, ".hoist/config.toml", readLocal(t, dir, ".hoist/config.toml")+"ignore = [\"/docs/\", \"/docker/\", \"/Dockerfile\"]\n")
	plain := audienceRun(t, dir, "verify", "--extra") + audienceRun(t, dir, "clean", "--ignored", "-n")
	checkAudience(t, "verify-ignored.json.txt", audienceRun(t, dir, "verify", "--extra", "--json"))
	mem.Put("/www/docs/setup.md", "# Setup\nchanged on the server\n")
	plain += audienceRun(t, dir, "clean", "--ignored", "--yes", "--show-diff")
	mem.Put("/www/docs/setup.md", "# Setup\n")
	plain += audienceRun(t, dir, "clean", "--ignored", "--yes") + audienceRun(t, dir, "rollback", "--yes")
	checkAudience(t, "clean-ignored.plain.txt", plain)
	checkAudience(t, "clean-ignored.json.txt", audienceRun(t, dir, "clean", "--ignored", "--yes", "--json"))
}

// A second release push: the upload into a copy of the live release, the
// shared links, the tasks, the switch and the removal of the oldest release.
func TestAudienceRelease(t *testing.T) {
	t.Parallel()
	for _, json := range []bool{false, true} {
		t.Run(strconv.FormatBool(json), func(t *testing.T) { audienceRelease(t, json) })
	}
}

func audienceRelease(t *testing.T, json bool) {
	rt := testRuntime(t)
	rt.Now = func() time.Time { return time.Date(2026, 12, 9, 9, 15, 0, 0, time.UTC) }
	setenv(t, "GITHUB_ACTOR", "alex")
	dir := sshProject(t, "shared = [\".env\", \"storage/\"]\nkeep_releases = 1\n[targets.web.tasks]\nbefore_switch = [\"migrate\"]\n"+
		"[tasks.migrate]\nrun = \"php artisan migrate --force\"\n")
	releaseServer(t, map[string]string{"/www/shared/.env": "APP_KEY=x"})
	if out, errOut, code := run(t, dir, "push", "--yes"); code != 0 {
		t.Fatalf("first push %d\n%s\n%s", code, out, errOut)
	}
	commitChange(t, dir, "css/site.css", "body{}")
	rt.Now = func() time.Time { return time.Date(2026, 12, 10, 9, 15, 0, 0, time.UTC) }
	args := []string{"push", "--yes"}
	name := "release.plain.txt"
	if json {
		args, name = append(args, "--json"), "release.json.txt"
	}
	checkAudience(t, name, audienceRun(t, dir, args...))
}
