package app

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/rasalas/hoist/internal/meta"
	"github.com/rasalas/hoist/internal/remote"
	"github.com/rasalas/hoist/internal/remote/remotetest"
)

// reviewer is a person in the push review who presses p on every drifted
// upload, then confirms unless a merge left conflicts.
type reviewer struct {
	Nobody
	t     *testing.T
	rows  []PullRow
	diffs []string
}

func (r *reviewer) Review(_ context.Context, rv Review) (Selection, bool, error) {
	if rv.Pull == nil {
		r.t.Fatal("push offers no p")
	}
	sel := Selection{Files: make([]bool, len(rv.Plan.Files)), Deletes: make([]bool, len(rv.Plan.Deletes))}
	for i, f := range rv.Plan.Files {
		sel.Files[i] = true
		if f.Drift == "" {
			continue
		}
		row := rv.Pull(i)
		r.rows = append(r.rows, row)
		if row.Conflict {
			return Selection{Conflict: true}, true, nil
		}
		r.diffs = append(r.diffs, rv.Diff(false, i))
	}
	return sel, true, nil
}

func gitIn(t *testing.T, dir string, args ...string) {
	t.Helper()
	c := exec.Command("git", args...)
	c.Dir = dir
	c.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.invalid",
		"GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.invalid", "GIT_CONFIG_GLOBAL=/dev/null")
	if out, err := c.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

func put(t *testing.T, dir, name, body string) {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

// reviewPullApp deploys a five-line index.php to a staging target in memory
// and returns an App whose push review is ix.
func reviewPullApp(t *testing.T, ix Interactor) (*App, string, *remotetest.Mem) {
	t.Helper()
	dir, _ := filepath.EvalSymlinks(t.TempDir())
	gitIn(t, dir, "init", "-q", "-b", "main")
	put(t, dir, "index.php", "a\nb\nc\nd\ne\n")
	put(t, dir, ".hoist/config.toml", "[targets.web]\nenv = \"staging\"\nprotocol = \"sftp\"\nhost = \"deploy.example.invalid\"\nuser = \"u\"\nremote_root = \"/www\"\npassword = \"env:NEVER\"\n")
	gitIn(t, dir, "add", "index.php")
	gitIn(t, dir, "commit", "-qm", "base")
	mem := remotetest.NewMem(nil)
	rt := &Runtime{Dir: dir, Stdout: &strings.Builder{}, Stderr: &strings.Builder{}, Now: time.Now, TempDir: t.TempDir(), CacheDir: t.TempDir(),
		LookupEnv: func(k string) (string, bool) {
			return map[string]string{"HOIST_SSH_CONFIG": "none"}[k], k == "HOIST_SSH_CONFIG"
		},
		Dial: func(context.Context, remote.Options) (remote.Client, error) { return mem, nil }}
	first := &App{RT: rt, Out: discard{}, Ask: Nobody{}}
	if err := first.Push(context.Background(), PushOptions{Range: Range{All: true}, Yes: true}); err != nil {
		t.Fatalf("first push: %v", err)
	}
	return &App{RT: rt, Out: discard{}, Ask: ix, Interactive: true}, dir, mem
}

func TestPInTheReviewMergesAndUploads(t *testing.T) {
	t.Parallel()
	r := &reviewer{t: t}
	a, dir, mem := reviewPullApp(t, r)
	mem.Put("/www/index.php", "A\nb\nc\nd\ne\n")
	put(t, dir, "index.php", "a\nb\nc\nd\nE\n")
	gitIn(t, dir, "commit", "-qam", "local change")
	rec := &recorder{}
	a.Out = rec
	if err := a.Push(context.Background(), PushOptions{}); err != nil {
		t.Fatalf("push: %v", err)
	}
	// The plan card above the review still shows the drift; a line below says what p did.
	if !slices.Contains(rec.pass, "Merged the server's change into index.php (in the working tree)") {
		t.Errorf("no line about the merge: %q", rec.pass)
	}
	if len(r.rows) != 1 || !r.rows[0].File.Pulled || r.rows[0].File.Drift != "" || r.rows[0].Err != "" {
		t.Fatalf("rows %+v", r.rows)
	}
	if len(r.diffs) != 1 || !strings.Contains(r.diffs[0], "-a\n+A") {
		t.Errorf("enter shows what came from the server:\n%v", r.diffs)
	}
	if got, _ := mem.Get("/www/index.php"); got != "A\nb\nc\nd\nE\n" {
		t.Errorf("server %q", got)
	}
	b, _ := os.ReadFile(filepath.Join(dir, "index.php"))
	if string(b) != "A\nb\nc\nd\nE\n" {
		t.Errorf("local %q", b)
	}
	raw, _ := mem.Get("/www/.hoist/deployed.json")
	m, err := meta.ParseMarker([]byte(raw))
	if err != nil || len(m.Overlay) != 1 || m.Overlay[0] != "index.php" {
		t.Errorf("the merge is uncommitted, so the marker lists it: %+v %v", m, err)
	}
	if rec, _ := a.pulls(dir).Load("web"); len(rec) != 0 {
		t.Errorf("record after the upload: %v", rec)
	}
}

func TestPInTheReviewStopsOnAConflict(t *testing.T) {
	t.Parallel()
	r := &reviewer{t: t}
	a, dir, mem := reviewPullApp(t, r)
	mem.Put("/www/index.php", "server\nb\nc\nd\ne\n")
	put(t, dir, "index.php", "local\nb\nc\nd\ne\n")
	gitIn(t, dir, "commit", "-qam", "local change")
	err := a.Push(context.Background(), PushOptions{})
	if ExitCode(err) != ExitDrift || errors.Is(err, ErrCancelled) {
		t.Fatalf("err %v (exit %d)", err, ExitCode(err))
	}
	if got, _ := mem.Get("/www/index.php"); got != "server\nb\nc\nd\ne\n" {
		t.Errorf("the server must not change: %q", got)
	}
	b, _ := os.ReadFile(filepath.Join(dir, "index.php"))
	if !strings.Contains(string(b), "<<<<<<< local") {
		t.Errorf("local file:\n%s", b)
	}
}

// p never merges into the markers of an earlier pull.
func TestPInTheReviewOnAFileWithMarkers(t *testing.T) {
	t.Parallel()
	r := &reviewer{t: t}
	a, dir, mem := reviewPullApp(t, r)
	mem.Put("/www/index.php", "server\nb\nc\nd\ne\n")
	put(t, dir, "index.php", "local\nb\nc\nd\ne\n")
	gitIn(t, dir, "commit", "-qam", "local change")
	if err := a.Pull(context.Background(), PullOptions{}); ExitCode(err) != ExitDrift {
		t.Fatalf("pull: %v", err)
	}
	marked, _ := os.ReadFile(filepath.Join(dir, "index.php"))
	mem.Put("/www/index.php", "someone else\nb\nc\nd\ne\n")
	if err := a.Push(context.Background(), PushOptions{}); ExitCode(err) != ExitUsage {
		t.Fatalf("push: %v", err)
	}
	if len(r.rows) != 1 || r.rows[0].Conflict || !strings.Contains(r.rows[0].Err, "still has conflict markers, line 1") {
		t.Errorf("rows %+v", r.rows)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "index.php")); string(b) != string(marked) {
		t.Errorf("local file:\n%s", b)
	}
}
