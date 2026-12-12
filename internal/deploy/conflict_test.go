package deploy

import (
	"context"
	"errors"
	"os"
	"testing"

	"github.com/rasalas/hoist/internal/gitdiff"
)

const twoSides = "a\n<<<<<<< yours\nB\n=======\nX\n>>>>>>> server (web)\n"

// The gate refuses conflict markers in files the server has (read with the
// hash) and lacks (read once more), also with Force; the spec decides which.
func TestConflictMarkersBlockUnlessAllowed(t *testing.T) {
	t.Parallel()
	f := newFixture(t, map[string]string{"a.php": twoSides, "new.php": "n\n" + twoSides, "same.php": twoSides, "guide.md": twoSides},
		map[string]string{"www/a.php": "A1", "www/same.php": twoSides})
	spec := Spec{Kind: KindDeploy, Target: "t", RemoteRoot: "www", Temp: true, Backups: Backups{Dir: t.TempDir()},
		Uploads:   []Item{f.up("a.php", gitdiff.Modified), f.up("guide.md", gitdiff.Added), f.up("new.php", gitdiff.Added), f.up("same.php", gitdiff.Modified)},
		Conflicts: func(it Item) bool { return it.Rel != "guide.md" }}
	p, err := Prepare(context.Background(), f.srv, spec, nil)
	if err != nil {
		t.Fatal(err)
	}
	req := all(p, ConfirmYes)
	req.Force = true
	var e *ConflictError
	if _, err := Authorize(p, req); !errors.As(err, &e) || len(e.Files) != 2 ||
		e.Files[0].Item.Rel != "a.php" || e.Files[0].Line != 2 || e.Files[1].Item.Rel != "new.php" || e.Files[1].Line != 3 {
		t.Fatalf("conflicts: %v", err)
	}
	if _, err := Authorize(p, Request{Uploads: p.Uploads()[1:2], Confirm: ConfirmYes}); err != nil {
		t.Errorf("without the conflicted files: %v", err)
	}
	req.AllowConflicts = true
	if _, err := Authorize(p, req); err != nil {
		t.Errorf("allowed: %v", err)
	}
}

// A run that puts back what the server had checks nothing.
func TestConflictMarkersAreNotCheckedWithoutTheSpec(t *testing.T) {
	t.Parallel()
	f, p := gateFixture(t, false, map[string]string{"www/a.php": "A1", "www/old.php": "O"})
	if err := os.WriteFile(p.Uploads()[0].Local, []byte(twoSides), 0o600); err != nil {
		t.Fatal(err)
	}
	p2, err := Prepare(context.Background(), f.srv, p.spec, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Authorize(p2, all(p2, ConfirmYes)); err != nil {
		t.Error(err)
	}
}
