package cmd

import (
	"bytes"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/rasalas/hoist/internal/update/updatetest"
	"github.com/rasalas/hoist/internal/version"
)

// releaseBuild makes the test's runtime a release build of 0.1.0 at exe,
// with GitHub faked by gh.
func releaseBuild(t *testing.T) (gh *updatetest.Server, exe string) {
	gh = updatetest.New(t)
	exe = filepath.Join(t.TempDir(), "hoist")
	if runtime.GOOS == "windows" {
		exe += ".exe"
	}
	if err := os.WriteFile(exe, []byte("old hoist"), 0o755); err != nil {
		t.Fatal(err)
	}
	rt := testRuntime(t)
	rt.Version, rt.Release, rt.HTTP = "0.1.0", true, gh.Client()
	rt.Executable = func() (string, error) { return exe, nil }
	return gh, exe
}

func TestUpdateReplacesTheBinary(t *testing.T) {
	t.Parallel()
	gh, exe := releaseBuild(t)
	gh.Latest = "v0.2.0"
	gh.Release(t, "0.2.0", runtime.GOOS, runtime.GOARCH, []byte("new hoist"))
	out, errOut, code := run(t, t.TempDir(), "update")
	if code != 0 || !strings.Contains(out, "Updated hoist 0.1.0 → 0.2.0") {
		t.Fatalf("code %d\n%s\n%s", code, out, errOut)
	}
	if b, _ := os.ReadFile(exe); string(b) != "new hoist" {
		t.Errorf("binary = %q", b)
	}
	out, _, code = run(t, t.TempDir(), "update", "--check")
	if code != 0 || !strings.Contains(out, "hoist 0.2.0 is available") || !strings.Contains(out, "run hoist update") {
		t.Errorf("--check: code %d\n%s", code, out)
	}
}

func TestUpdateToAPinnedVersion(t *testing.T) {
	t.Parallel()
	gh, exe := releaseBuild(t)
	gh.Latest = "v0.3.0"
	gh.Release(t, "0.0.9", runtime.GOOS, runtime.GOARCH, []byte("older hoist"))
	out, errOut, code := run(t, t.TempDir(), "update", "--version", "v0.0.9")
	if code != 0 || !strings.Contains(out, "Updated hoist 0.1.0 → 0.0.9") {
		t.Fatalf("code %d\n%s\n%s", code, out, errOut)
	}
	if b, _ := os.ReadFile(exe); string(b) != "older hoist" {
		t.Errorf("binary = %q", b)
	}
}

func TestUpdateWhenUpToDate(t *testing.T) {
	t.Parallel()
	gh, exe := releaseBuild(t)
	gh.Latest = "v0.1.0"
	for _, args := range [][]string{{"update"}, {"update", "--check"}} {
		out, _, code := run(t, t.TempDir(), args...)
		if code != 0 || !strings.Contains(out, "hoist 0.1.0 is up to date") {
			t.Errorf("%v: code %d\n%s", args, code, out)
		}
	}
	if b, _ := os.ReadFile(exe); string(b) != "old hoist" {
		t.Errorf("binary = %q", b)
	}
}

func TestUpdateKeepsTheBinaryOnAChecksumMismatch(t *testing.T) {
	t.Parallel()
	gh, exe := releaseBuild(t)
	gh.Latest = "v0.2.0"
	gh.Release(t, "0.2.0", runtime.GOOS, runtime.GOARCH, []byte("new hoist"))
	for name := range gh.Files {
		if !strings.HasSuffix(name, "checksums.txt") {
			gh.Files[name] = updatetest.Archive(t, runtime.GOOS, "0.2.0", []byte("tampered"))
		}
	}
	_, errOut, code := run(t, t.TempDir(), "update")
	if code != exitFailure || !strings.Contains(errOut, "does not match its checksum") {
		t.Fatalf("code %d\n%s", code, errOut)
	}
	if b, _ := os.ReadFile(exe); string(b) != "old hoist" {
		t.Errorf("binary = %q", b)
	}
}

func TestUpdateLeavesOtherInstallsToTheirTool(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name, version, path, want string
		release                   bool
	}{
		{"homebrew", "0.1.0", "Cellar/hoist/0.1.0/bin/hoist", "brew upgrade hoist", true},
		{"go install", "0.1.0", "go/bin/hoist", "go install github.com/rasalas/hoist@v0.2.0", false},
		{"source", version.Dev, "hoist", "built from source", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			gh, _ := releaseBuild(t)
			gh.Latest = "v0.2.0"
			exe := filepath.Join(t.TempDir(), filepath.FromSlash(c.path))
			os.MkdirAll(filepath.Dir(exe), 0o755)
			os.WriteFile(exe, []byte("old hoist"), 0o755)
			rt := testRuntime(t)
			rt.Version, rt.Release = c.version, c.release
			rt.Executable = func() (string, error) { return exe, nil }
			_, errOut, code := run(t, t.TempDir(), "update")
			if code != exitUsage || !strings.Contains(errOut, c.want) {
				t.Errorf("code %d\n%s", code, errOut)
			}
			if b, _ := os.ReadFile(exe); string(b) != "old hoist" {
				t.Errorf("binary = %q", b)
			}
		})
	}
}

// runWithNotice runs hoist like Execute does, notice included.
func runWithNotice(t *testing.T, args ...string) (stderr string) {
	t.Helper()
	var out, errb bytes.Buffer
	rt := *testRuntime(t)
	rt.Stdout, rt.Stderr, rt.Dir = &out, &errb, t.TempDir()
	c, root := newCLI(&rt)
	root.SetArgs(args)
	err := root.Execute()
	c.updateNotice(err, 5*time.Second)
	return errb.String()
}

func TestUpdateNoticeAtMostOnceADay(t *testing.T) {
	t.Parallel()
	gh, _ := releaseBuild(t)
	gh.Latest = "v0.2.0"
	rt := testRuntime(t)
	rt.StdinTTY, rt.StdoutTTY = true, true
	now := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	rt.Now = func() time.Time { return now }
	notice := "hoist 0.2.0 is available (you have 0.1.0): run hoist update"

	if e := runWithNotice(t, "status"); !strings.Contains(e, notice) {
		t.Fatalf("first run:\n%s", e)
	}
	now = now.Add(time.Hour)
	if e := runWithNotice(t, "status"); strings.Contains(e, notice) || gh.Requests.Load() != 1 {
		t.Fatalf("an hour later: %d requests\n%s", gh.Requests.Load(), e)
	}
	now = now.Add(24 * time.Hour)
	if e := runWithNotice(t, "status"); !strings.Contains(e, notice) || gh.Requests.Load() != 2 {
		t.Fatalf("a day later: %d requests\n%s", gh.Requests.Load(), e)
	}
	gh.Latest = "v0.1.0"
	now = now.Add(25 * time.Hour)
	if e := runWithNotice(t, "status"); strings.Contains(e, "available") {
		t.Fatalf("up to date:\n%s", e)
	}
}

func TestUpdateNoticeStaysQuiet(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name  string
		setup func(t *testing.T)
		args  []string
	}{
		{"opted out", func(t *testing.T) { setenv(t, "HOIST_NO_UPDATE_CHECK", "1") }, nil},
		{"ci", func(t *testing.T) { setenv(t, "CI", "true") }, nil},
		{"demo", func(t *testing.T) { setenv(t, "HOIST_DEMO", filepath.Join(t.TempDir(), "none")) }, nil},
		{"no terminal", func(t *testing.T) { testRuntime(t).StdinTTY = false }, nil},
		{"json", nil, []string{"status", "--json"}},
		{"porcelain", nil, []string{"status", "--porcelain"}},
		{"version", nil, []string{"version"}},
		{"source build", func(t *testing.T) { testRuntime(t).Release = false }, nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			gh, _ := releaseBuild(t)
			gh.Latest = "v0.2.0"
			rt := testRuntime(t)
			rt.StdinTTY, rt.StdoutTTY = true, true
			if c.setup != nil {
				c.setup(t)
			}
			args := c.args
			if args == nil {
				args = []string{"status"}
			}
			if e := runWithNotice(t, args...); strings.Contains(e, "available") || gh.Requests.Load() != 0 {
				t.Errorf("%d requests\n%s", gh.Requests.Load(), e)
			}
		})
	}
}

func TestUpdateIsRefusedInTheDemo(t *testing.T) {
	t.Parallel()
	gh, _ := releaseBuild(t)
	gh.Latest = "v0.2.0"
	setenv(t, "HOIST_DEMO", filepath.Join(t.TempDir(), "none"))
	_, errOut, code := run(t, t.TempDir(), "update")
	if code != exitUsage || gh.Requests.Load() != 0 {
		t.Errorf("code %d, %d requests\n%s", code, gh.Requests.Load(), errOut)
	}
}
