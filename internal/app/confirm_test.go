package app

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/rasalas/hoist/internal/deploy"
	"github.com/rasalas/hoist/internal/gitdiff"
	"github.com/rasalas/hoist/internal/remote/remotetest"
)

// prepared is an upload of a.php (server A1) and a delete of old.php, with a
// leftover temp file next to a.php.
func prepared(t *testing.T, live bool, server string) *deploy.Prepared {
	t.Helper()
	dir := t.TempDir()
	local := filepath.Join(dir, "a.php")
	if err := os.WriteFile(local, []byte("A2"), 0o644); err != nil {
		t.Fatal(err)
	}
	mem := remotetest.NewMem(map[string]string{"www/a.php": server, "www/old.php": "O", "www/.a.php.hoist-0a0b0c0d.tmp": "x"})
	base := func(it deploy.Item) (deploy.Expect, error) {
		return deploy.ExpectContent([]byte(map[string]string{"a.php": "A1", "old.php": "O"}[it.Rel])), nil
	}
	p, err := deploy.Prepare(context.Background(), mem, deploy.Spec{Kind: deploy.KindDeploy, Target: "t", Live: live, RemoteRoot: "www",
		Temp: true, Backups: deploy.Backups{Dir: t.TempDir()},
		Uploads: []deploy.Item{{Op: deploy.Upload, Kind: gitdiff.Modified, Rel: "a.php", Local: local, Remote: "www/a.php", Size: 2}},
		Deletes: []deploy.Item{{Op: deploy.Delete, Kind: gitdiff.Deleted, Rel: "old.php", Remote: "www/old.php"}},
		Base:    base}, nil)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func all(p *deploy.Prepared) deploy.Request {
	return deploy.Request{Uploads: p.Uploads(), Deletes: p.Deletes(), Armed: true}
}

type answers struct {
	Nobody
	review *Selection // nil: no review in this audience
	yes    bool
	err    error
	asked  string
}

func (a *answers) Review(context.Context, Review) (Selection, bool, error) {
	if a.review == nil {
		return Selection{}, false, nil
	}
	return *a.review, true, nil
}

func (a *answers) YesNo(q string, def bool) (bool, error) {
	a.asked = q
	return a.yes, a.err
}

// confirm runs Confirm with a review whose selection picks per row.
func confirm(p *deploy.Prepared, req deploy.Request, yes bool, ix Interactor, rep Reporter, q string) (deploy.Approval, error) {
	pick := func(sel Selection) deploy.Request {
		r := deploy.Request{Armed: true}
		for i, it := range p.Uploads() {
			if sel.Files == nil || sel.Files[i] {
				r.Uploads = append(r.Uploads, it)
			}
		}
		for i, it := range p.Deletes() {
			if sel.Deletes != nil && sel.Deletes[i] {
				r.Deletes = append(r.Deletes, it)
			}
		}
		return r
	}
	return Confirm(context.Background(), p, req, yes, ix, Review{}, pick, rep, q)
}

type notes struct {
	forced    int
	leftovers int
}

func (n *notes) Forced(d []deploy.State) { n.forced += len(d) }
func (n *notes) LeftoversKept(k int)     { n.leftovers += k }

func TestConfirmByAudience(t *testing.T) {
	t.Parallel()
	t.Run("--yes on staging", func(t *testing.T) {
		t.Parallel()
		p := prepared(t, false, "A1")
		n := &notes{}
		a, err := confirm(p, all(p), true, Nobody{}, n, "?")
		if ups, dels := a.Selection(); err != nil || len(ups) != 1 || len(dels) != 1 {
			t.Fatalf("%v %v %v", ups, dels, err)
		}
		if n.leftovers != 1 {
			t.Errorf("leftover notice %d", n.leftovers)
		}
	})
	t.Run("--yes on LIVE", func(t *testing.T) {
		t.Parallel()
		p := prepared(t, true, "A1")
		if _, err := confirm(p, all(p), true, &answers{review: &Selection{}}, &notes{}, "?"); !errors.Is(err, deploy.ErrYesOnLive) {
			t.Errorf("err %v", err)
		}
	})
	t.Run("nobody to ask", func(t *testing.T) {
		t.Parallel()
		p := prepared(t, false, "A1")
		if _, err := confirm(p, all(p), false, Nobody{}, &notes{}, "?"); !errors.Is(err, deploy.ErrUnconfirmed) {
			t.Errorf("err %v", err)
		}
	})
	t.Run("prompt", func(t *testing.T) {
		t.Parallel()
		p := prepared(t, true, "A1")
		ix := &answers{yes: true}
		if _, err := confirm(p, all(p), false, ix, &notes{}, "Upload?"); err != nil || ix.asked != "Upload?" {
			t.Errorf("yes: %v, asked %q", err, ix.asked)
		}
		ix = &answers{}
		if _, err := confirm(p, all(p), false, ix, &notes{}, "Upload?"); !errors.Is(err, ErrDeclined) {
			t.Errorf("no: %v", err)
		}
	})
	t.Run("review decides the selection", func(t *testing.T) {
		t.Parallel()
		p := prepared(t, true, "A1")
		sel := Selection{Files: []bool{true}, Deletes: []bool{false}}
		n := &notes{}
		a, err := confirm(p, all(p), false, &answers{review: &sel}, n, "?")
		if ups, dels := a.Selection(); err != nil || len(ups) != 1 || len(dels) != 0 {
			t.Fatalf("%v %v %v", ups, dels, err)
		}
		if n.leftovers != 0 {
			t.Error("the review shows leftovers itself")
		}
	})
	t.Run("drift", func(t *testing.T) {
		t.Parallel()
		p := prepared(t, false, "hotfix")
		var de *deploy.DriftError
		if _, err := confirm(p, all(p), true, Nobody{}, &notes{}, "?"); !errors.As(err, &de) {
			t.Fatalf("err %v", err)
		}
		req := all(p)
		req.Force = true
		n := &notes{}
		if _, err := confirm(p, req, true, Nobody{}, n, "?"); err != nil || n.forced != 1 {
			t.Errorf("forced: %v, notices %d", err, n.forced)
		}
	})
}
