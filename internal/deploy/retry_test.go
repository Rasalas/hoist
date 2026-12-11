package deploy

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rasalas/hoist/internal/gitdiff"
	"github.com/rasalas/hoist/internal/remote"
)

// flaky drops the connection on chosen calls. A dropped session fails every
// call until Reconnect, like a real one.
type flaky struct {
	remote.Client
	mu           sync.Mutex
	dropUpload   map[string]int // path suffix → uploads that lose the connection
	dropRename   string         // suffix: the rename happens, then the reply is lost
	loseRename   string         // suffix: the connection drops before the rename
	dropRemove   string         // suffix: the delete happens, then the reply is lost
	vanishRename string         // suffix: the temp file disappears and the connection drops
	dead         bool
	reconnects   int
	noReconnect  bool
}

var errLost = fmt.Errorf("read tcp: %w", io.ErrUnexpectedEOF)

func (f *flaky) check() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.dead {
		return errLost
	}
	return nil
}

func (f *flaky) drop() error {
	f.mu.Lock()
	f.dead = true
	f.mu.Unlock()
	return errLost
}

func (f *flaky) Reconnect(context.Context) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.noReconnect {
		return errors.New("connection refused")
	}
	f.reconnects++
	f.dead = false
	return nil
}

func (f *flaky) Upload(ctx context.Context, r io.Reader, p string) error {
	if err := f.check(); err != nil {
		return err
	}
	for suf, n := range f.dropUpload {
		if strings.Contains(p, suf) && n > 0 {
			f.dropUpload[suf] = n - 1
			_, _ = io.CopyN(io.Discard, r, 1) // part of the file went out
			return f.drop()
		}
	}
	return f.Client.Upload(ctx, r, p)
}

func (f *flaky) Rename(ctx context.Context, from, to string) error {
	if err := f.check(); err != nil {
		return err
	}
	if f.loseRename != "" && strings.HasSuffix(to, f.loseRename) {
		f.loseRename = ""
		return f.drop()
	}
	if f.vanishRename != "" && strings.HasSuffix(to, f.vanishRename) {
		f.vanishRename = ""
		_ = f.Client.Remove(ctx, from)
		return f.drop()
	}
	if f.dropRename != "" && strings.HasSuffix(to, f.dropRename) {
		f.dropRename = ""
		if err := f.Client.Rename(ctx, from, to); err != nil {
			return err
		}
		return f.drop()
	}
	return f.Client.Rename(ctx, from, to)
}

func (f *flaky) Remove(ctx context.Context, p string) error {
	if err := f.check(); err != nil {
		return err
	}
	if f.dropRemove != "" && strings.HasSuffix(p, f.dropRemove) {
		f.dropRemove = ""
		_ = f.Client.Remove(ctx, p)
		return f.drop()
	}
	return f.Client.Remove(ctx, p)
}

func (f *flaky) Stat(ctx context.Context, p string) (remote.Entry, error) {
	if err := f.check(); err != nil {
		return remote.Entry{}, err
	}
	return f.Client.Stat(ctx, p)
}

func (f *flaky) MkdirAll(ctx context.Context, d string) error {
	if err := f.check(); err != nil {
		return err
	}
	return f.Client.MkdirAll(ctx, d)
}

func retryFixture(t *testing.T) (*fixture, []Item, []Item) {
	f := newFixture(t, map[string]string{"a.php": "A2", "b.php": "B2", "c.php": "C2"},
		map[string]string{"www/a.php": "A1", "www/b.php": "B1", "www/old.php": "O"})
	return f, []Item{f.up("a.php", gitdiff.Modified), f.up("b.php", gitdiff.Modified), f.up("c.php", gitdiff.Added)}, []Item{del("old.php")}
}

func runFlaky(t *testing.T, f *fixture, fl *flaky, ups, dels []Item) Outcome {
	t.Helper()
	return runFlakyWith(t, f, fl, ups, dels)
}

func runFlakyWith(t *testing.T, f *fixture, fl remote.Client, ups, dels []Item) Outcome {
	t.Helper()
	job := f.job(f.srv, ups, dels, nil)
	job.RetryDelays = []time.Duration{time.Millisecond, time.Millisecond, time.Millisecond}
	job.approved = true
	return FilePhase{}.Execute(context.Background(), fl, job, nil)
}

func TestLostConnectionInPhase1IsRetried(t *testing.T) {
	f, ups, dels := retryFixture(t)
	fl := &flaky{Client: f.srv, dropUpload: map[string]int{".b.php.hoist-": 2}}
	out := runFlaky(t, f, fl, ups, dels)
	if out.State != Complete || fl.reconnects != 2 {
		t.Fatalf("state %s, reconnects %d: %v", out.State, fl.reconnects, out.Err)
	}
	if got := mustGet(t, f, "www/b.php"); got != "B2" {
		t.Errorf("b.php = %q", got)
	}
	if len(out.Warnings) == 0 || !strings.Contains(out.Warnings[0], "uploading b.php") {
		t.Errorf("warnings %v", out.Warnings)
	}
}

func TestPhase1GivesUpAfterTheRetries(t *testing.T) {
	f, ups, dels := retryFixture(t)
	fl := &flaky{Client: f.srv, dropUpload: map[string]int{".b.php.hoist-": 10}}
	out := runFlaky(t, f, fl, ups, dels)
	// Three retries, then one more redial to remove the temp files.
	if out.State != Unchanged || fl.reconnects != 4 {
		t.Fatalf("state %s, reconnects %d", out.State, fl.reconnects)
	}
	if got := mustGet(t, f, "www/a.php"); got != "A1" {
		t.Errorf("a.php = %q", got)
	}
	for _, p := range f.srv.Paths() {
		if strings.Contains(p, ".hoist-") {
			t.Errorf("temp file left: %s", p)
		}
	}
}

func TestPhase1WithoutReconnectStopsAndSaysSo(t *testing.T) {
	f, ups, dels := retryFixture(t)
	fl := &flaky{Client: f.srv, dropUpload: map[string]int{".b.php.hoist-": 1}, noReconnect: true}
	out := runFlaky(t, f, fl, ups, dels)
	if out.State != Unchanged || !strings.Contains(out.Err.Error(), "reconnecting failed") {
		t.Fatalf("%s %v", out.State, out.Err)
	}
	if len(out.Left) != 2 || !strings.Contains(out.Left[0], "a.php.hoist-") || !strings.Contains(out.Left[1], "b.php.hoist-") {
		t.Errorf("the temp file of a.php stays on a dead connection; left %v", out.Left)
	}
}

func TestLostRenameReplyIsCheckedNotRepeated(t *testing.T) {
	f, ups, dels := retryFixture(t)
	fl := &flaky{Client: f.srv, dropRename: "www/b.php"}
	out := runFlaky(t, f, fl, ups, dels)
	if out.State != Complete || fl.reconnects != 1 {
		t.Fatalf("%s %v reconnects %d", out.State, out.Err, fl.reconnects)
	}
	if got := mustGet(t, f, "www/b.php"); got != "B2" {
		t.Errorf("b.php = %q", got)
	}
}

func TestRenameLostBeforeItRanIsRepeatedOnce(t *testing.T) {
	f, ups, dels := retryFixture(t)
	fl := &flaky{Client: f.srv, loseRename: "www/b.php", dropRemove: "www/old.php"}
	out := runFlaky(t, f, fl, ups, dels)
	if out.State != Complete || fl.reconnects != 2 {
		t.Fatalf("%s %v reconnects %d", out.State, out.Err, fl.reconnects)
	}
	want := map[string]string{"www/a.php": "A2", "www/b.php": "B2", "www/c.php": "C2"}
	got := f.files()
	delete(got, "www/.hoist/.htaccess")
	delete(got, "www/.hoist/deployed.json")
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("server %v", got)
	}
}

func TestPhase2RestoresWhenTheServerStaysAway(t *testing.T) {
	f, ups, dels := retryFixture(t)
	fl := &flaky{Client: f.srv, loseRename: "www/b.php"}
	job := f.job(f.srv, ups, dels, nil)
	job.RetryDelays = []time.Duration{time.Millisecond}
	job.approved = true
	// The first reconnect fails, so the run cannot tell where b.php is.
	fl.noReconnect = true
	out := FilePhase{}.Execute(context.Background(), fl, job, nil)
	if out.State != Inconsistent || len(out.RestoreErrs) == 0 {
		t.Fatalf("%s %v %v", out.State, out.Err, out.RestoreErrs)
	}
}

func TestPhase2RestoresAfterReconnecting(t *testing.T) {
	f, ups, dels := retryFixture(t)
	// b.php's temp file is gone after the drop and the target still has the
	// old content: the rename cannot be confirmed, so a.php is restored.
	fl := &flaky{Client: f.srv, vanishRename: "www/b.php"}
	job := f.job(f.srv, ups, dels, nil)
	job.RetryDelays = []time.Duration{time.Millisecond}
	job.approved = true
	out := FilePhase{}.Execute(context.Background(), fl, job, nil)
	if out.State != Restored {
		t.Fatalf("%s %v %v", out.State, out.Err, out.RestoreErrs)
	}
	if got := mustGet(t, f, "www/a.php"); got != "A1" {
		t.Errorf("a.php = %q", got)
	}
}
