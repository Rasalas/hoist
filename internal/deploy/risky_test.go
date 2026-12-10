package deploy

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/rasalas/hoist/internal/config"
	"github.com/rasalas/hoist/internal/gitdiff"
)

func TestRiskFollowsTheListAndTheTarget(t *testing.T) {
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{".gitignore": "/vendor/\n"})
	m, err := NewMapper(dir, &config.Target{RemoteRoot: "www", Include: []string{"/vendor/"},
		Risky: []string{"*.ini"}, AllowRisky: []string{".env.example"}})
	if err != nil {
		t.Fatal(err)
	}
	for rel, want := range map[string]string{
		"dump.sql":                "*.sql",
		"config/.env":             ".env*",
		".env.example":            "",
		"app/tests/UserTest.php":  "tests/",
		"index.php":               "",
		"php.ini":                 "*.ini",
		"vendor/acme/tests/A.php": "", // include files skip the built-in list
		"vendor/acme/conf.ini":    "*.ini",
		"backup.tar.gz":           "*.tar.*",
		"keys/id_rsa":             "id_*",
	} {
		if got := m.Risk(filepath.Join(dir, filepath.FromSlash(rel))); got != want {
			t.Errorf("%s: risk %q, want %q", rel, got, want)
		}
	}
}

func riskyPrepared(t *testing.T, live bool) *Prepared {
	t.Helper()
	f := newFixture(t, map[string]string{"a.php": "A", "dump.sql": "S"}, nil)
	risky := f.up("dump.sql", gitdiff.Added)
	risky.Risky = "*.sql"
	p, err := Prepare(context.Background(), f.srv, Spec{Kind: KindDeploy, Target: "t", Live: live, RemoteRoot: "www", Temp: true,
		Backups: Backups{Dir: t.TempDir()}, Uploads: []Item{f.up("a.php", gitdiff.Added), risky}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestRiskyUploadsNeedAnOptInOnLive(t *testing.T) {
	p := riskyPrepared(t, true)
	ch, err := p.Check(Request{Uploads: p.Uploads()})
	if err != nil {
		t.Fatal(err)
	}
	if len(ch.Uploads) != 1 || len(ch.RiskyLeftOut) != 1 || ch.RiskyLeftOut[0].Rel != "dump.sql" {
		t.Fatalf("uploads %+v left out %+v", ch.Uploads, ch.RiskyLeftOut)
	}
	if ch, _ = p.Check(Request{Uploads: p.Uploads(), AllowRisky: true}); len(ch.Uploads) != 2 {
		t.Fatalf("with AllowRisky: %+v", ch.Uploads)
	}
	q := riskyPrepared(t, false)
	if ch, _ = q.Check(Request{Uploads: q.Uploads()}); len(ch.Uploads) != 2 {
		t.Fatalf("staging: %+v", ch.Uploads)
	}
}
