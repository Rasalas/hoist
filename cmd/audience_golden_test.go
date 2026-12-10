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
	s = reSHA.ReplaceAllString(s, "<sha>")
	s = reTook.ReplaceAllString(s, "in <took>")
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
