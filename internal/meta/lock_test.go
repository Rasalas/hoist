package meta

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/rasalas/hoist/internal/remote"
	"github.com/rasalas/hoist/internal/remote/remotetest"
)

func newLock(token string, at time.Time) *Lock {
	return &Lock{Schema: 1, Token: token, Owner: LockOwner{User: "t", Host: "box", PID: 7}, Operation: "push", AcquiredAt: at, ExpiresAt: at.Add(LockTTL)}
}

func TestLockAcquireHoldAndTakeOver(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	mem := remotetest.NewMem(map[string]string{"www/index.php": "x"})
	s := Store{C: mem, Root: "www"}

	a := newLock("aaaa", now)
	got, err := s.AcquireLock(ctx, a, now)
	if err != nil || got.TakenOver != nil || !got.CreatedDir {
		t.Fatalf("first acquire: %+v %v", got, err)
	}
	if h, _ := mem.Get("www/.hoist/.htaccess"); !strings.Contains(h, "Deny") {
		t.Error("the lock folder must be protected")
	}

	b := newLock("bbbb", now.Add(time.Minute))
	_, err = s.AcquireLock(ctx, b, now.Add(time.Minute))
	var le *LockedError
	if !errors.As(err, &le) || le.Lock.Token != "aaaa" || !strings.Contains(err.Error(), "t on box (pid 7)") {
		t.Fatalf("held lock: %v", err)
	}

	// Renewing moves the expiry; another run's renewal fails once it is gone.
	a.ExpiresAt = now.Add(4 * time.Minute).Add(LockTTL)
	if err := s.RenewLock(ctx, a); err != nil {
		t.Fatal(err)
	}
	if cur, _ := s.ReadLock(ctx); !cur.ExpiresAt.Equal(a.ExpiresAt) {
		t.Errorf("renewed lock expires %v", cur.ExpiresAt)
	}

	later := a.ExpiresAt.Add(time.Second)
	got, err = s.AcquireLock(ctx, b, later)
	if err != nil || got.TakenOver == nil || got.TakenOver.Token != "aaaa" || got.CreatedDir {
		t.Fatalf("expired lock: %+v %v", got, err)
	}
	if err := s.RenewLock(ctx, a); !errors.Is(err, ErrLockLost) {
		t.Errorf("renewing a lost lock: %v", err)
	}
	// Releasing someone else's lock leaves it.
	if err := s.ReleaseLock(ctx, a, true); err != nil {
		t.Fatal(err)
	}
	if cur, _ := s.ReadLock(ctx); cur == nil || cur.Token != "bbbb" {
		t.Fatalf("released the wrong lock: %+v", cur)
	}
	// The holder's release with tidy removes the folder it created.
	if err := s.ReleaseLock(ctx, b, true); err != nil {
		t.Fatal(err)
	}
	if strings.Join(mem.Paths(), ",") != "www/index.php" || mem.Dirs["www/.hoist"] {
		t.Errorf("after release: %v %v", mem.Paths(), mem.Dirs)
	}
}

func TestReleaseKeepsAFolderWithAMarker(t *testing.T) {
	ctx := context.Background()
	now := time.Now()
	mem := remotetest.NewMem(nil)
	s := Store{C: mem, Root: "www"}
	l := newLock("aaaa", now)
	if _, err := s.AcquireLock(ctx, l, now); err != nil {
		t.Fatal(err)
	}
	_ = mem.Upload(ctx, strings.NewReader("{}"), "www/.hoist/deployed.json")
	if err := s.ReleaseLock(ctx, l, true); err != nil {
		t.Fatal(err)
	}
	if strings.Join(mem.Paths(), ",") != "www/.hoist/.htaccess,www/.hoist/deployed.json" {
		t.Errorf("after release: %v", mem.Paths())
	}
}

func TestDamagedLockIsTakenOver(t *testing.T) {
	ctx := context.Background()
	mem := remotetest.NewMem(map[string]string{"www/.hoist/lock.json": "garbage"})
	s := Store{C: mem, Root: "www"}
	if _, err := s.ReadLock(ctx); !errors.Is(err, ErrDamagedLock) {
		t.Fatalf("read: %v", err)
	}
	got, err := s.AcquireLock(ctx, newLock("aaaa", time.Now()), time.Now())
	if err != nil || got.TakenOver == nil {
		t.Fatalf("%+v %v", got, err)
	}
}

// racer writes its own lock right after hoist renamed its lock into place.
type racer struct {
	remote.Client
	done bool
}

func (r *racer) Rename(ctx context.Context, from, to string) error {
	if err := r.Client.Rename(ctx, from, to); err != nil {
		return err
	}
	if strings.HasSuffix(to, LockFile) && !r.done {
		r.done = true
		other := newLock("zzzz", time.Now())
		return r.Client.Upload(ctx, strings.NewReader(string(other.Encode())), to)
	}
	return nil
}

func TestAcquireReadsTheLockBack(t *testing.T) {
	mem := remotetest.NewMem(nil)
	s := Store{C: &racer{Client: mem}, Root: "www"}
	_, err := s.AcquireLock(context.Background(), newLock("aaaa", time.Now()), time.Now())
	var le *LockedError
	if !errors.As(err, &le) || le.Lock.Token != "zzzz" {
		t.Fatalf("lost race: %v", err)
	}
}
