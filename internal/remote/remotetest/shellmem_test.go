package remotetest

import (
	"bytes"
	"context"
	"errors"
	"io/fs"
	"strings"
	"testing"

	"github.com/rasalas/hoist/internal/remote"
)

func TestShellMemLinksAndRenames(t *testing.T) {
	ctx := context.Background()
	m := NewShellMem(map[string]string{"app/releases/a/index.php": "a", "app/releases/b/index.php": "b"})
	if err := m.Symlink(ctx, "releases/a", "app/current"); err != nil {
		t.Fatal(err)
	}
	if got, _ := m.Get("app/current/index.php"); got != "a" {
		t.Errorf("through the link: %q", got)
	}
	es, err := m.List(ctx, "app/current")
	if err != nil || len(es) != 1 || es[0].Path != "app/current/index.php" {
		t.Errorf("list %+v %v", es, err)
	}
	es, _ = m.List(ctx, "app")
	var link remote.Entry
	for _, e := range es {
		if e.Name == "current" {
			link = e
		}
	}
	if !link.IsLink || !link.IsDir {
		t.Errorf("current entry %+v", link)
	}

	if err := m.Symlink(ctx, "releases/b", "app/.current.tmp"); err != nil {
		t.Fatal(err)
	}
	if err := m.PosixRename(ctx, "app/.current.tmp", "app/current"); err != nil {
		t.Fatal(err)
	}
	if got, _ := m.ReadLink(ctx, "app/current"); got != "releases/b" {
		t.Errorf("current -> %q", got)
	}
	if _, err := m.ReadLink(ctx, "app/.current.tmp"); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("tmp link left: %v", err)
	}
	if err := m.Symlink(ctx, "x", "app/current"); !errors.Is(err, fs.ErrExist) {
		t.Errorf("symlink over a link: %v", err)
	}

	// A staging folder moves into place as a whole.
	if err := m.MkdirAll(ctx, "app/releases/c.hoist-staging/sub"); err != nil {
		t.Fatal(err)
	}
	if err := m.Upload(ctx, strings.NewReader("c"), "app/releases/c.hoist-staging/sub/x"); err != nil {
		t.Fatal(err)
	}
	if err := m.PosixRename(ctx, "app/releases/c.hoist-staging", "app/releases/c"); err != nil {
		t.Fatal(err)
	}
	if got, ok := m.Get("app/releases/c/sub/x"); !ok || got != "c" {
		t.Errorf("moved folder: %q %v", got, ok)
	}
	if err := m.PosixRename(ctx, "app/releases/c", "app/releases/a"); err == nil {
		t.Error("a folder replaced a non-empty one")
	}
	if err := m.Remove(ctx, "app/current"); err != nil {
		t.Fatal(err)
	}
	if _, ok := m.Get("app/releases/b/index.php"); !ok {
		t.Error("removing the link removed its target")
	}
}

func TestShellMemExec(t *testing.T) {
	ctx := context.Background()
	m := NewShellMem(nil)
	if _, err := m.Exec(ctx, "true", remote.ExecOptions{}); !errors.Is(err, ErrNoExec) {
		t.Errorf("no handler: %v", err)
	}
	m.Run = func(_ context.Context, cmd string, o remote.ExecOptions) (int, error) {
		_, _ = o.Stdout.Write([]byte(cmd))
		return 2, nil
	}
	var out bytes.Buffer
	if code, err := m.Exec(ctx, "php -v", remote.ExecOptions{Stdout: &out}); code != 2 || err != nil || out.String() != "php -v" {
		t.Errorf("%d %v %q", code, err, out.String())
	}
	if strings.Join(m.Commands, ";") != "true;php -v" {
		t.Errorf("commands %v", m.Commands)
	}
	if sh, ok := remote.AsShell(m); !ok || sh != remote.ShellClient(m) {
		t.Error("AsShell")
	}
}
