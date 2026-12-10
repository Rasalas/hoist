package app

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rasalas/hoist/internal/remote/remotetest"
)

type discard struct{}

func (discard) Emit(Event) {}

func TestRemoteDir(t *testing.T) {
	t.Parallel()
	cases := []struct {
		root string
		args []string
		want string
	}{
		{"/var/www", nil, "/var/www"},
		{"/var/www", []string{"wp-content"}, "/var/www/wp-content"},
		{"/var/www", []string{"/etc"}, "/etc"},
		{"", nil, "."},
		{"httpdocs", []string{"."}, "httpdocs"},
	}
	for _, c := range cases {
		arg := ""
		if len(c.args) > 0 {
			arg = c.args[0]
		}
		if got := RemoteDir(c.root, arg); got != c.want {
			t.Errorf("remoteDir(%q, %v) = %q, want %q", c.root, c.args, got, c.want)
		}
	}
}

func TestEnsureGitignoreIsIdempotent(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, ".gitignore"), []byte("vendor/\n.hoist/backups/"), 0o644); err != nil {
		t.Fatal(err)
	}
	a := &App{RT: &Runtime{}, Out: discard{}}
	for i := 0; i < 2; i++ {
		if err := a.ensureGitignore(dir); err != nil {
			t.Fatal(err)
		}
	}
	data, _ := os.ReadFile(filepath.Join(dir, ".gitignore"))
	if got := string(data); strings.Count(got, "config.local.toml") != 1 || strings.Count(got, "backups/\n") != 1 || !strings.HasPrefix(got, "vendor/\n") {
		t.Errorf(".gitignore = %q", got)
	}
}

func TestRootRelMapsBrowsePathsBelowTheRemoteRoot(t *testing.T) {
	mem := remotetest.NewMem(nil)
	for _, c := range []struct{ root, p, want string }{
		{"www", "/www/app/index.php", "app/index.php"},
		{"/var/www", "/var/www/index.php", "index.php"},
		{"", "/index.php", "index.php"},
		{"www", "/etc/hosts", "/etc/hosts"},
	} {
		if got := rootRel(mem, c.root, c.p); got != c.want {
			t.Errorf("rootRel(%q, %q) = %q, want %q", c.root, c.p, got, c.want)
		}
	}
}
