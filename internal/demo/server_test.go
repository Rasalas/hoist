package demo

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rasalas/hoist/internal/remote"
)

func TestServerStaysInItsFolder(t *testing.T) {
	dir := t.TempDir()
	s := newServer(dir, pace{}, &taskSim{})
	ctx := context.Background()
	if err := os.MkdirAll(s.root, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"../../escape.txt", "/../escape.txt", "a/../../../escape.txt"} {
		if err := s.Upload(ctx, strings.NewReader("x"), p); err != nil {
			t.Fatalf("upload %s: %v", p, err)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "escape.txt")); err == nil {
		t.Fatal("a path escaped the server folder")
	}
	if got, ok := s.Get("/escape.txt"); !ok || got != "x" {
		t.Errorf("/escape.txt = %q, %v", got, ok)
	}
	// Links live in links.json; an absolute target stays on the server.
	if err := s.Symlink(ctx, "/", "/up"); err != nil {
		t.Fatal(err)
	}
	if err := s.Upload(ctx, strings.NewReader("y"), "/up/../../via-link.txt"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "via-link.txt")); err == nil {
		t.Fatal("a link escaped the server folder")
	}
}

func TestServerReleaseCommands(t *testing.T) {
	s := newServer(t.TempDir(), pace{}, &taskSim{})
	ctx := context.Background()
	for p, c := range map[string]string{"/app/releases/r1/index.php": "v1", "/app/shared/.env": "KEY=1"} {
		if err := s.Put(p, c); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.Symlink(ctx, "../../shared/.env", "/app/releases/r1/.env"); err != nil {
		t.Fatal(err)
	}
	var errb bytes.Buffer
	if code, _ := s.Exec(ctx, "cp -a --reflink=auto '/app/releases/r1' '/app/releases/r2'", remote.ExecOptions{Stderr: &errb}); code != 0 {
		t.Fatalf("cp: %d %s", code, errb.String())
	}
	if got, ok := s.Get("/app/releases/r2/.env"); !ok || got != "KEY=1" {
		t.Errorf("copied link reads %q, %v", got, ok)
	}
	if err := s.Symlink(ctx, "releases/r2", "/app/.current.tmp"); err != nil {
		t.Fatal(err)
	}
	if err := s.PosixRename(ctx, "/app/.current.tmp", "/app/current"); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.Get("/app/current/index.php"); got != "v1" {
		t.Errorf("current/index.php = %q", got)
	}
	var out bytes.Buffer
	s.Exec(ctx, `find . \( -type f -o -type l \) -print0`, remote.ExecOptions{Dir: "/app/current", Stdout: &out})
	if got := strings.Split(strings.TrimSuffix(out.String(), "\x00"), "\x00"); strings.Join(got, ",") != "./.env,./index.php" {
		t.Errorf("find = %q", got)
	}
	if code, _ := s.Exec(ctx, "rm -rf -- '/app/releases/r1'", remote.ExecOptions{}); code != 0 {
		t.Fatal(code)
	}
	if _, ok := s.Link("/app/releases/r1/.env"); ok {
		t.Error("rm -rf left the link of r1")
	}
	if code, _ := s.Exec(ctx, "php -r 'system(\"id\");'", remote.ExecOptions{}); code != 127 {
		t.Errorf("unknown commands are not simulated, got %d", code)
	}
}
