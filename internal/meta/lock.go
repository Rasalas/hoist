package meta

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"time"
)

// LockFile is the deploy lock inside Dir (ADR 030).
const LockFile = "lock.json"

// LockTTL is how long a lock holds without being renewed.
const LockTTL = 5 * time.Minute

// LockPath is where the deploy lock lives below the remote root.
func LockPath(root string) string { return DirPath(root) + "/" + LockFile }

// maxLockSize caps how much of lock.json is read.
const maxLockSize = 64 << 10

// LockOwner is the hoist run that holds a lock.
type LockOwner struct {
	User string `json:"user,omitempty"`
	Host string `json:"host,omitempty"` // the local machine's name
	PID  int    `json:"pid,omitempty"`
}

// Lock is .hoist/lock.json: one run of hoist is changing the server.
type Lock struct {
	Schema       int       `json:"schema"`
	Token        string    `json:"token"` // tells the holder's own writes apart
	Owner        LockOwner `json:"owner"`
	Operation    string    `json:"operation"` // push, rollback, …
	Target       string    `json:"target,omitempty"`
	HoistVersion string    `json:"hoist_version,omitempty"`
	AcquiredAt   time.Time `json:"acquired_at"`
	ExpiresAt    time.Time `json:"expires_at"`
}

// Expired reports whether the lock no longer holds at now.
func (l *Lock) Expired(now time.Time) bool { return !now.Before(l.ExpiresAt) }

// Holder is "tbuck on mbp.local (pid 4242)".
func (l *Lock) Holder() string {
	who := l.Owner.User
	if who == "" {
		who = "someone"
	}
	if l.Owner.Host != "" {
		who += " on " + l.Owner.Host
	}
	if l.Owner.PID > 0 {
		who += fmt.Sprintf(" (pid %d)", l.Owner.PID)
	}
	return who
}

// Encode renders the lock as indented JSON.
func (l *Lock) Encode() []byte {
	b, _ := json.MarshalIndent(l, "", "  ")
	return append(b, '\n')
}

// ParseLock decodes lock.json.
func ParseLock(data []byte) (*Lock, error) {
	var l Lock
	if err := json.NewDecoder(bytes.NewReader(data)).Decode(&l); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrDamagedLock, err)
	}
	if l.Schema < 1 || l.Token == "" || l.ExpiresAt.IsZero() {
		return nil, fmt.Errorf("%w: missing schema, token or expiry", ErrDamagedLock)
	}
	return &l, nil
}

// LockedError means another run holds the lock.
type LockedError struct{ Lock *Lock }

func (e *LockedError) Error() string {
	return fmt.Sprintf("the server is locked by %s since %s (hoist %s)", e.Lock.Holder(),
		e.Lock.AcquiredAt.UTC().Format("2006-01-02 15:04 UTC"), e.Lock.Operation)
}

// ErrLockLost means the lock this run held was taken over or removed.
var ErrLockLost = errors.New("the deploy lock was taken over or removed by another run")

// ReadLock fetches the lock; nil without one. A damaged lock returns an error.
func (s Store) ReadLock(ctx context.Context) (*Lock, error) {
	var buf bytes.Buffer
	err := s.C.Download(ctx, LockPath(s.Root), &buf, maxLockSize)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", LockPath(s.Root), err)
	}
	return ParseLock(buf.Bytes())
}

// Acquired is what AcquireLock found.
type Acquired struct {
	TakenOver  *Lock // an expired or damaged lock that was replaced
	CreatedDir bool  // .hoist/ did not exist before
}

// AcquireLock takes the lock for l, best effort: a lock held by someone
// else stops with a LockedError; an expired or damaged one is taken over.
// The lock is written to a temp name, renamed into place and read back, so
// of two runs racing for it at most one keeps it.
func (s Store) AcquireLock(ctx context.Context, l *Lock, now time.Time) (Acquired, error) {
	var got Acquired
	cur, rerr := s.ReadLock(ctx)
	switch {
	case errors.Is(rerr, ErrDamagedLock):
		got.TakenOver = &Lock{Operation: "unknown"}
	case rerr != nil:
		return got, rerr
	case cur != nil && cur.Token != l.Token && !cur.Expired(now):
		return got, &LockedError{Lock: cur}
	case cur != nil && cur.Token != l.Token:
		got.TakenOver = cur
	}
	if _, err := s.C.Stat(ctx, DirPath(s.Root)); errors.Is(err, fs.ErrNotExist) {
		got.CreatedDir = true
		if err := s.C.MkdirAll(ctx, DirPath(s.Root)); err != nil {
			return got, fmt.Errorf("create %s folder: %w", Dir, err)
		}
	}
	if _, err := s.C.Stat(ctx, HtaccessPath(s.Root)); errors.Is(err, fs.ErrNotExist) {
		if err := Put(ctx, s.C, bytes.NewReader([]byte(Htaccess)), HtaccessPath(s.Root), NewRunID()); err != nil {
			return got, fmt.Errorf("write %s/%s: %w", Dir, HtaccessFile, err)
		}
	}
	if err := s.writeLock(ctx, l); err != nil {
		return got, err
	}
	back, err := s.ReadLock(ctx)
	if err != nil {
		return got, err
	}
	if back == nil || back.Token != l.Token {
		if back != nil {
			return got, &LockedError{Lock: back}
		}
		return got, ErrLockLost
	}
	return got, nil
}

// RenewLock moves the expiry of a held lock; ErrLockLost when it is no longer ours.
func (s Store) RenewLock(ctx context.Context, l *Lock) error {
	cur, err := s.ReadLock(ctx)
	if err != nil && !errors.Is(err, ErrDamagedLock) {
		return err
	}
	if cur == nil || cur.Token != l.Token {
		return ErrLockLost
	}
	return s.writeLock(ctx, l)
}

// ReleaseLock removes the lock if it is still this run's. With tidy (the
// lock created .hoist/) a folder left holding only .htaccess goes too.
func (s Store) ReleaseLock(ctx context.Context, l *Lock, tidy bool) error {
	cur, err := s.ReadLock(ctx)
	if err != nil || cur == nil || cur.Token != l.Token {
		return err
	}
	if err := s.RemoveLock(ctx); err != nil {
		return err
	}
	if !tidy {
		return nil
	}
	es, err := s.C.List(ctx, DirPath(s.Root))
	if err != nil {
		return nil
	}
	for _, e := range es {
		if e.Name != HtaccessFile {
			return nil
		}
	}
	_ = s.C.Remove(ctx, HtaccessPath(s.Root))
	_ = s.C.RemoveDir(ctx, DirPath(s.Root))
	return nil
}

// RemoveLock deletes the lock whoever holds it (hoist unlock).
func (s Store) RemoveLock(ctx context.Context) error {
	if err := s.C.Remove(ctx, LockPath(s.Root)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("remove %s/%s: %w", Dir, LockFile, err)
	}
	return nil
}

func (s Store) writeLock(ctx context.Context, l *Lock) error {
	if err := Put(ctx, s.C, bytes.NewReader(l.Encode()), LockPath(s.Root), NewRunID()); err != nil {
		return fmt.Errorf("write %s/%s: %w", Dir, LockFile, err)
	}
	return nil
}

// ErrDamagedLock is a lock.json that does not parse; acquiring takes it over.
var ErrDamagedLock = errors.New("invalid deploy lock")
