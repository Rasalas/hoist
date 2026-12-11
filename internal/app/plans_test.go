package app

import (
	"errors"
	"os"
	"testing"
	"time"

	"github.com/rasalas/hoist/internal/private"
)

func TestPlanStore(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)
	s := PlanStore{Dir: t.TempDir() + "/plans", Now: func() time.Time { return now }}
	old := &SavedPlan{Schema: 1, ID: "0000aaaa", Command: "push", ExpiresAt: now.Add(-time.Minute)}
	p := &SavedPlan{Schema: 1, ID: "1234abcd", Command: "push", CreatedAt: now, ExpiresAt: now.Add(PlanTTL), Options: PlanOptions{Paths: []string{"a"}}}
	for _, x := range []*SavedPlan{old, p} {
		if err := s.Save(x); err != nil {
			t.Fatal(err)
		}
	}
	if err := private.Check(p.Path); err != nil {
		t.Fatalf("plan file: %v", err)
	}
	if _, err := os.Stat(old.Path); !os.IsNotExist(err) {
		t.Errorf("saving did not prune the expired plan: %v", err)
	}
	back, err := s.Load(p.ID, "push")
	if err != nil || back.Options.Paths[0] != "a" || back.Path != p.Path {
		t.Fatalf("load %+v %v", back, err)
	}
	var pe *PlanError
	for name, id := range map[string]string{"bad id": "nope", "unknown": "ffffffff"} {
		if _, err := s.Load(id, "push"); !errors.As(err, &pe) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, err := s.Load(p.ID, "rollback"); !errors.As(err, &pe) {
		t.Errorf("other command: %v", err)
	}
	s.Now = func() time.Time { return now.Add(PlanTTL + time.Minute) }
	if _, err := s.Load(p.ID, "push"); !errors.As(err, &pe) {
		t.Errorf("expired: %v", err)
	}
	if _, err := os.Stat(p.Path); !os.IsNotExist(err) {
		t.Error("an expired plan stays after Load")
	}
}
