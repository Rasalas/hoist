//go:build integration

package deploy

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/rasalas/hoist/internal/gitdiff"
	"github.com/rasalas/hoist/internal/remote/remotetest"
	"github.com/rasalas/hoist/internal/remote/testservers"
)

// ftpServer is pure-ftpd without TLS: listings with minute precision and no MLSD.
func ftpServer(t *testing.T) testservers.Server {
	for _, s := range testservers.All {
		if s.Name == "ftp" {
			return s
		}
	}
	t.Fatal("no ftp test server")
	return testservers.Server{}
}

func TestLiveRecheckStopsBeforeTheSwap(t *testing.T) {
	l := newLive(t, ftpServer(t), itLocal, itServer)
	ctx := context.Background()
	fc := &remotetest.Faults{Client: l.c, OnUpload: func(p string) error {
		if strings.Contains(p, ".new.css.hoist-") {
			// Same size, same minute: only the hash can tell.
			return l.c.Upload(ctx, strings.NewReader("vX"), l.root+"/index.php")
		}
		return nil
	}}
	ups, dels := l.items()
	out := execute(ctx, fc, l.job(fc, ups, dels, nil), nil)
	var ch *ChangedError
	if out.State != Unchanged || out.Stage != StageRecheck || !errors.As(out.Err, &ch) || len(ch.Changes) != 1 || ch.Changes[0].Rel != "index.php" {
		t.Fatalf("outcome %+v", out)
	}
	got := l.files()
	want := map[string]string{"index.php": "vX", ".htaccess": "H1", "old.php": "O", "keep.txt": "K"}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("server after the stop: %v", got)
	}
}

// TestLiveRecheckCost logs what the re-check adds to a run of 300 files in
// 10 folders: written right before the run they are hashed, a few seconds
// before it MDTM proves them unchanged. With HOIST_RECHECK_COST=1 the test
// also waits three minutes and measures again.
func TestLiveRecheckCost(t *testing.T) {
	s := ftpServer(t)
	local, server := map[string]string{}, map[string]string{}
	for d := 0; d < 10; d++ {
		for f := 0; f < 30; f++ {
			rel := fmt.Sprintf("dir%02d/file%02d.php", d, f)
			server[rel] = strings.Repeat("o", 2000+f)
			local[rel] = strings.Repeat("n", 2000+f)
		}
	}
	l := newLive(t, s, local, server)
	measure := func(name string) *Recheck {
		t.Helper()
		var ups []Item
		for rel := range local {
			ups = append(ups, l.up(rel, gitdiff.Modified))
		}
		out := execute(context.Background(), l.c, l.job(l.c, ups, nil, nil), nil)
		if out.State != Complete || out.Recheck == nil {
			t.Fatalf("%s: outcome %+v", name, out)
		}
		r := out.Recheck
		t.Logf("%s: %d files, run %v, re-check %v (%.1f%%), %d folders listed, %d files timed, %d files hashed",
			name, len(ups), out.Took.Round(time.Millisecond), r.Took.Round(time.Millisecond), 100*float64(r.Took)/float64(out.Took), r.Folders, r.Timed, r.Hashed)
		for rel, c := range local { // swap the sides for the next run
			local[rel] = strings.Repeat("o", len(c))
			writeFiles(t, l.local, map[string]string{rel: local[rel]})
		}
		return r
	}
	measure("written right before the run")
	// MDTM tells these apart from a write after the inspection; the listing's minute cannot.
	time.Sleep(5 * time.Second)
	if r := measure("written 5 seconds before the run"); r.Hashed != 0 || r.Timed != 300 {
		t.Errorf("MDTM did not spare the downloads: %+v", r)
	}
	if os.Getenv("HOIST_RECHECK_COST") == "" {
		return
	}
	// Listings show minutes; the rule subtracts the clock offset and a minute of margin.
	time.Sleep(time.Until(time.Now().Truncate(time.Minute).Add(3*time.Minute + 5*time.Second)))
	measure("written three minutes earlier")
}
