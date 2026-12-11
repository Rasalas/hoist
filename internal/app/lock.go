package app

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/rasalas/hoist/internal/meta"
	"github.com/rasalas/hoist/internal/remote"
)

// lockHold is the deploy lock a run holds on the server (ADR 030). Its
// methods are safe on a nil hold, so runs without a lock call them too.
type lockHold struct {
	ctx   context.Context // for renewals; not cancelled by ctrl+c
	store meta.Store
	lock  meta.Lock
	now   func() time.Time
	warn  func(string)

	mu      sync.Mutex
	renewed time.Time
	lost    bool
	tidy    bool // the lock created .hoist/; remove it again if nothing else landed there
	keeping bool // a keepAlive is running
}

// releaseTimeout bounds releasing the lock after ctrl+c.
const releaseTimeout = 5 * time.Second

// lockRun takes the deploy lock for the rest of the run: inspection,
// review and execution renew it through a.held. release gives it back.
func (a *App) lockRun(ctx context.Context, s *Session, c remote.Client, operation string) (release func(), err error) {
	h, err := a.acquireLock(ctx, s, c, operation)
	if err != nil {
		return func() {}, err
	}
	a.held = h
	return func() { h.release(); a.held = nil }, nil
}

// acquireLock takes the deploy lock for operation. A lock held by another
// run stops with a LockedError; an expired one is taken over with a warning.
func (a *App) acquireLock(ctx context.Context, s *Session, c remote.Client, operation string) (*lockHold, error) {
	tok := make([]byte, 8)
	_, _ = rand.Read(tok)
	now := a.RT.now().UTC().Truncate(time.Second)
	h := &lockHold{ctx: context.WithoutCancel(ctx), store: meta.Store{C: c, Root: s.Target.RemoteRoot}, now: a.RT.now, renewed: now,
		warn: func(m string) { a.emit(Warn{Text: m, Now: true}) },
		lock: meta.Lock{Schema: 1, Token: hex.EncodeToString(tok), Operation: operation, Target: s.Target.Name, HoistVersion: a.RT.Version,
			Owner:      meta.LockOwner{User: a.localUser(), Host: a.RT.host(), PID: a.RT.pid()},
			AcquiredAt: now, ExpiresAt: now.Add(meta.LockTTL)}}
	got, err := h.store.AcquireLock(ctx, &h.lock, now)
	if err != nil {
		return nil, err
	}
	h.tidy = got.CreatedDir
	if prev := got.TakenOver; prev != nil {
		a.emit(Warn{Text: "took over an expired deploy lock: " + lockSummary(prev)})
	}
	return h, nil
}

// lockSummary is "alex on alex-laptop (pid 4242), hoist push since 2026-12-10 15:04 UTC".
func lockSummary(l *meta.Lock) string {
	s := l.Holder() + ", hoist " + l.Operation
	if !l.AcquiredAt.IsZero() {
		s += " since " + l.AcquiredAt.UTC().Format("2006-01-02 15:04 UTC")
	}
	return s
}

// touch renews the lock once half its time has passed. Call it only while
// nothing else uses the client.
func (h *lockHold) touch() {
	if h == nil {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.lost || h.now().Sub(h.renewed) < meta.LockTTL/2 {
		return
	}
	h.renewLocked(h.ctx)
}

func (h *lockHold) renewLocked(ctx context.Context) {
	now := h.now().UTC().Truncate(time.Second)
	h.lock.ExpiresAt = now.Add(meta.LockTTL)
	if err := h.store.RenewLock(ctx, &h.lock); err != nil {
		if errors.Is(err, meta.ErrLockLost) {
			h.lost = true
			h.warn("the deploy lock was taken over or removed by another run; this run continues without it")
			return
		}
		h.warn("could not renew the deploy lock: " + err.Error())
		return
	}
	h.renewed = now
}

// between is the engine's hook between two remote steps.
func (h *lockHold) between() func(context.Context) {
	if h == nil {
		return nil
	}
	return func(context.Context) { h.touch() }
}

// keepAlive renews the lock in the background while a person reviews the
// plan; the client is idle then. The returned function stops it.
func (h *lockHold) keepAlive() func() {
	if h == nil {
		return func() {}
	}
	h.mu.Lock()
	nested := h.keeping
	h.keeping = true
	h.mu.Unlock()
	if nested { // the outer one renews already
		return func() {}
	}
	ctx := h.ctx
	stop := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		t := time.NewTicker(meta.LockTTL / 3)
		defer t.Stop()
		for {
			select {
			case <-stop:
				return
			case <-ctx.Done():
				return
			case <-t.C:
				h.mu.Lock()
				if !h.lost {
					h.renewLocked(ctx)
				}
				h.mu.Unlock()
			}
		}
	}()
	return func() {
		close(stop)
		<-done
		h.mu.Lock()
		h.keeping = false
		h.mu.Unlock()
	}
}

// release removes the lock if it is still this run's, also after ctrl+c.
func (h *lockHold) release() {
	if h == nil {
		return
	}
	ctx, cancel := context.WithTimeout(h.ctx, releaseTimeout)
	defer cancel()
	h.mu.Lock()
	defer h.mu.Unlock()
	if err := h.store.ReleaseLock(ctx, &h.lock, h.tidy); err != nil {
		h.warn(fmt.Sprintf("could not release the deploy lock (%v); it expires at %s", err, h.lock.ExpiresAt.Local().Format("15:04")))
	}
}

// lockedOut reports a lock held by another run (exit 1).
func (a *App) lockedOut(rep *RunReport, err error) error {
	var le *meta.LockedError
	if !errors.As(err, &le) {
		if rep != nil {
			return a.fail(rep, Failure(fmt.Errorf("deploy lock: %w", err)))
		}
		return Failure(fmt.Errorf("deploy lock: %w", err))
	}
	l := le.Lock
	notes := []Note{badNote("locked by " + lockSummary(l)),
		muted("the lock expires at " + l.ExpiresAt.UTC().Format("2006-01-02 15:04 UTC") + " unless that run renews it"),
		muted("nothing was changed; wait for that run to finish, or run hoist unlock if it died")}
	a.emit(Message{Kind: MessageFail, Title: []string{"Another hoist run is changing this server"}, Notes: notes})
	if rep == nil {
		return Silent(ExitFailure)
	}
	rep.Result = "locked"
	rep.Lock = l
	return a.done(rep, Silent(ExitFailure))
}

// lockNote shows a held lock on the target card.
func lockNote(l *meta.Lock, now time.Time) []Note {
	if l == nil || l.Expired(now) {
		return nil
	}
	return []Note{warnNote("locked by " + lockSummary(l))}
}

// foreignLock notes a lock that is not this run's on the target card.
func (a *App) foreignLock(l *meta.Lock) []Note {
	if l == nil || (a.held != nil && a.held.lock.Token == l.Token) {
		return nil
	}
	return lockNote(l, a.RT.now())
}
