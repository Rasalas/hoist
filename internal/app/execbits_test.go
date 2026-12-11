package app

import (
	"path/filepath"
	"testing"

	"github.com/rasalas/hoist/internal/deploy"
	"github.com/rasalas/hoist/internal/gitdiff"
)

// On Windows the release tar takes the exec bit from git, not the file.
func TestExecBitsComeFromGit(t *testing.T) {
	dir := t.TempDir()
	gitIn(t, dir, "init", "-q")
	put(t, dir, "site/artisan", "<?php\n")
	put(t, dir, "site/index.php", "<?php\n")
	put(t, dir, "site/build/run", "#!/bin/sh\n")
	put(t, dir, "site/build/data", "x\n")
	gitIn(t, dir, "add", "site/artisan", "site/index.php")
	gitIn(t, dir, "update-index", "--chmod=+x", "site/artisan")
	gitIn(t, dir, "commit", "-q", "-m", "a")
	repo, err := gitdiff.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	site := filepath.Join(repo.Root, "site")
	exec := execBits(&planned{repo: repo, mapper: &deploy.Mapper{LocalDir: site}})
	for rel, want := range map[string]bool{"artisan": true, "index.php": false, "build/run": true, "build/data": false, "missing": false} {
		if got := exec(rel, filepath.Join(site, filepath.FromSlash(rel))); got != want {
			t.Errorf("%s: exec %v, want %v", rel, got, want)
		}
	}
}
