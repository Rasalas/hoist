package deploy

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/rasalas/hoist/internal/gitdiff"
	"github.com/rasalas/hoist/internal/meta"
	"github.com/rasalas/hoist/internal/remote/remotetest"
)

// recheckFixture has old files, filler writes that age them, and one file
// written last, so only that one is recent enough to need a download.
func recheckFixture(t *testing.T) *fixture {
	f := newFixture(t, map[string]string{"a.php": "A2", "recent.php": "R2", "sub/b.php": "B"},
		map[string]string{"www/a.php": "A1", "www/old.php": "O"})
	for _, p := range []string{"x1", "x2", "x3", "x4", "x5"} {
		f.srv.Put("filler/"+p, "")
	}
	f.srv.Put("www/recent.php", "R1")
	return f
}

func (f *fixture) recheckJob(c *remotetest.Faults) *Job {
	return f.job(c, []Item{f.up("a.php", gitdiff.Modified), f.up("recent.php", gitdiff.Modified), f.up("sub/b.php", gitdiff.Added)},
		[]Item{del("old.php")}, baseOf(map[string]string{"a.php": "A1", "recent.php": "R1", "old.php": "O"}))
}

// onLastTemp runs change once, when phase 1 uploads the temp file of sub/b.php.
func onLastTemp(change func()) func(string) error {
	return func(p string) error {
		if strings.Contains(p, "b.php.hoist-") {
			change()
		}
		return nil
	}
}

func TestRecheckPassesAnUnchangedServer(t *testing.T) {
	f := recheckFixture(t)
	fc := &remotetest.Faults{Client: f.srv}
	out := execute(context.Background(), fc, f.recheckJob(fc), nil)
	if out.State != Complete || out.Recheck == nil {
		t.Fatalf("outcome %+v", out)
	}
	// www and www/sub are listed; only recent.php is too new to trust its listing.
	if r := out.Recheck; r.Folders != 2 || r.Hashed != 1 {
		t.Errorf("recheck %+v", r)
	}
}

func TestRecheckStopsBeforeTheSwap(t *testing.T) {
	for name, change := range map[string]func(f *fixture){
		"new size":           func(f *fixture) { f.srv.Put("www/a.php", "hotfix") },
		"same size and time": func(f *fixture) { f.srv.Rewrite("www/recent.php", "R9") },
		"deleted":            func(f *fixture) { _ = f.srv.Remove(context.Background(), "www/old.php") },
		"created":            func(f *fixture) { f.srv.Put("www/sub/b.php", "someone else's") },
	} {
		t.Run(name, func(t *testing.T) {
			f := recheckFixture(t)
			fc := &remotetest.Faults{Client: f.srv}
			job := f.recheckJob(fc)
			before := f.files()
			fc.OnUpload = onLastTemp(func() {
				change(f)
				before = f.files()
			})
			out := execute(context.Background(), fc, job, nil)
			var ch *ChangedError
			if out.State != Unchanged || out.Stage != StageRecheck || !errors.As(out.Err, &ch) || len(ch.Changes) != 1 {
				t.Fatalf("outcome %+v", out)
			}
			after := f.files()
			for p := range after {
				if meta.IsLeftover(p[strings.LastIndex(p, "/")+1:]) {
					t.Errorf("temp file left: %s", p)
				}
			}
			for p, c := range before {
				if !meta.IsLeftover(p[strings.LastIndex(p, "/")+1:]) && after[p] != c {
					t.Errorf("%s changed by the stopped run: %q -> %q", p, c, after[p])
				}
			}
			if _, ok := after["www/.hoist/deployed.json"]; ok {
				t.Error("marker written")
			}
		})
	}
}

// An exact time (MLST, MDTM) proves a file unchanged that the minute of its
// listing cannot; a write after the inspection still needs the download.
func TestRecheckAsksForExactTimes(t *testing.T) {
	f := recheckFixture(t)
	f.srv.Age(time.Hour)
	fc := &remotetest.Faults{Client: remotetest.Exact{Mem: f.srv}}
	out := execute(context.Background(), fc, f.recheckJob(fc), nil)
	if out.State != Complete || out.Recheck == nil {
		t.Fatalf("outcome %+v", out)
	}
	if r := out.Recheck; r.Folders != 2 || r.Hashed != 0 || r.Timed != 1 {
		t.Errorf("recheck %+v", r)
	}

	f = recheckFixture(t)
	f.srv.Age(time.Hour)
	fc = &remotetest.Faults{Client: remotetest.Exact{Mem: f.srv}}
	job := f.recheckJob(fc)
	fc.OnUpload = onLastTemp(func() { f.srv.Rewrite("www/recent.php", "R9") })
	out = execute(context.Background(), fc, job, nil)
	var ch *ChangedError
	if out.State != Unchanged || !errors.As(out.Err, &ch) || len(ch.Changes) != 1 || ch.Changes[0].Rel != "recent.php" {
		t.Fatalf("outcome %+v", out)
	}
	if r := out.Recheck; r.Hashed != 1 {
		t.Errorf("recheck %+v", r)
	}
}
