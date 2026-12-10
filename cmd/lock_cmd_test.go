package cmd

import (
	"context"
	"encoding/json"
	"io"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rasalas/hoist/internal/meta"
	"github.com/rasalas/hoist/internal/remote"
	"github.com/rasalas/hoist/internal/remote/remotetest"
)

// placeLock puts another run's lock on the server.
func placeLock(t *testing.T, mem *remotetest.Mem, acquired time.Time) {
	t.Helper()
	l := &meta.Lock{Schema: 1, Token: "other", Owner: meta.LockOwner{User: "alice", Host: "build-7", PID: 99}, Operation: "push",
		AcquiredAt: acquired.UTC(), ExpiresAt: acquired.UTC().Add(meta.LockTTL)}
	_ = mem.MkdirAll(context.Background(), "/www/.hoist")
	if err := mem.Upload(context.Background(), strings.NewReader(string(l.Encode())), "/www/.hoist/lock.json"); err != nil {
		t.Fatal(err)
	}
}

func TestHeldLockStopsAPush(t *testing.T) {
	t.Parallel()
	dir := project(t, "staging")
	mem := fakeServer(t, atBase())
	placeLock(t, mem, time.Now().Add(-time.Minute))

	out, errOut, code := run(t, dir, "push", "--yes")
	if code != 1 || !strings.Contains(out, "Another hoist run is changing this server") || !strings.Contains(out, "alice on build-7 (pid 99), hoist push since") {
		t.Fatalf("code %d\n%s\n%s", code, out, errOut)
	}
	if got := mustGet(t, mem, "/www/index.php"); got != "v1" {
		t.Errorf("a locked-out push changed the server: %q", got)
	}
	out, _, code = run(t, dir, "push", "--yes", "--json")
	var doc struct {
		Result string `json:"result"`
		Lock   struct {
			Owner     meta.LockOwner `json:"owner"`
			Operation string         `json:"operation"`
			Token     string         `json:"token"`
		} `json:"lock"`
	}
	if err := json.Unmarshal([]byte(out), &doc); err != nil || code != 1 || doc.Result != "locked" || doc.Lock.Owner.User != "alice" || doc.Lock.Token != "" {
		t.Errorf("json: %v %+v\n%s", err, doc, out)
	}

	// Status shows the lock; --plan works but says so.
	out, _, _ = run(t, dir, "status")
	if !strings.Contains(out, "locked by alice on build-7") {
		t.Errorf("status does not show the lock:\n%s", out)
	}
}

func TestExpiredLockIsTakenOverAndReleased(t *testing.T) {
	t.Parallel()
	dir := project(t, "staging")
	mem := fakeServer(t, atBase())
	placeLock(t, mem, time.Now().Add(-time.Hour))
	out, errOut, code := run(t, dir, "push", "--yes", "--delete")
	if code != 0 || !strings.Contains(errOut+out, "took over an expired deploy lock: alice on build-7") {
		t.Fatalf("code %d\n%s\n%s", code, out, errOut)
	}
	if _, ok := mem.Get("/www/.hoist/lock.json"); ok {
		t.Error("the lock must be released after the run")
	}
}

func TestLockIsReleasedAfterAFailedRunAndTidied(t *testing.T) {
	t.Parallel()
	dir := project(t, "staging")
	mem := fakeServer(t, map[string]string{"/www/index.php": "hotfix", "/www/old.php": "x"})
	if _, _, code := run(t, dir, "push", "--yes"); code != exitDrift {
		t.Fatalf("expected drift, got %d", code)
	}
	if got := strings.Join(mem.Paths(), ","); got != "/www/index.php,/www/old.php" {
		t.Errorf("a run that changed nothing left %v", got)
	}
}

// lockLog counts writes of the lock file.
type lockLog struct {
	remote.Client
	mu     sync.Mutex
	writes int
}

func (l *lockLog) Upload(ctx context.Context, r io.Reader, p string) error {
	if strings.Contains(p, ".lock.json.hoist-") {
		l.mu.Lock()
		l.writes++
		l.mu.Unlock()
	}
	return l.Client.Upload(ctx, r, p)
}

func TestLockIsRenewedDuringALongRun(t *testing.T) {
	t.Parallel()
	dir := project(t, "staging")
	for i := 0; i < 6; i++ {
		write(t, dir, "f"+string(rune('a'+i))+".php", "x")
	}
	git(t, dir, "add", "-A")
	git(t, dir, "commit", "-qm", "more")
	ll := &lockLog{Client: remotetest.NewMem(atBase())}
	fakeServerClient(t, ll)
	var mu sync.Mutex
	clock := time.Now()
	testRuntime(t).Now = func() time.Time { // every look at the clock is a minute later
		mu.Lock()
		defer mu.Unlock()
		clock = clock.Add(time.Minute)
		return clock
	}
	if out, errOut, code := run(t, dir, "push", "--yes"); code != 0 {
		t.Fatalf("code %d\n%s\n%s", code, out, errOut)
	}
	if ll.writes < 2 {
		t.Errorf("the lock was written %d times; it should be renewed during the run", ll.writes)
	}
}

func TestUnlock(t *testing.T) {
	t.Parallel()
	dir := project(t, "staging")
	mem := fakeServer(t, atBase())
	out, _, code := run(t, dir, "unlock", "--yes")
	if code != 0 || !strings.Contains(out, "No deploy lock on web") {
		t.Errorf("no lock: %d\n%s", code, out)
	}
	placeLock(t, mem, time.Now())
	if _, errOut, code := run(t, dir, "unlock"); code != exitUsage || !strings.Contains(errOut, "--yes") {
		t.Errorf("unlock without confirmation: %d %s", code, errOut)
	}
	out, _, code = run(t, dir, "unlock", "--yes")
	if code != 0 || !strings.Contains(out, "held by alice on build-7") || !strings.Contains(out, "Removed the deploy lock") {
		t.Fatalf("unlock: %d\n%s", code, out)
	}
	if _, ok := mem.Get("/www/.hoist/lock.json"); ok {
		t.Error("lock still there")
	}
}

func TestUnlockOnLiveNeedsATerminal(t *testing.T) {
	t.Parallel()
	dir := project(t, "")
	mem := fakeServer(t, atBase())
	placeLock(t, mem, time.Now())
	_, errOut, code := run(t, dir, "unlock", "--yes")
	if code != exitUsage || !strings.Contains(errOut, "LIVE target without a terminal") {
		t.Errorf("code %d: %s", code, errOut)
	}
	if _, ok := mem.Get("/www/.hoist/lock.json"); !ok {
		t.Error("the lock must stay")
	}
}
