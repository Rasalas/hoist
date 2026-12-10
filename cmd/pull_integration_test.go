//go:build integration

package cmd

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rasalas/hoist/internal/remote"
	"github.com/rasalas/hoist/internal/remote/remotetest"
	"github.com/rasalas/hoist/internal/remote/testservers"
)

func TestLivePullAndPush(t *testing.T) {
	var s testservers.Server
	for _, srv := range testservers.All {
		if srv.Name == "ftps" {
			s = srv
		}
	}
	dir, root := liveProject(t, s)
	h := "--trust-host-key"
	commitChange(t, dir, "index.php", "a\nb\nc\nd\ne\n")
	if out, errOut, code := run(t, dir, "push", "--yes", h, "--all"); code != 0 {
		t.Fatalf("--all: %d\n%s\n%s", code, out, errOut)
	}
	srv := liveClient(t, s, root)
	if err := srv.Upload(context.Background(), strings.NewReader("A\nb\nc\nd\ne\n"), root+"/index.php"); err != nil {
		t.Fatal(err)
	}
	commitChange(t, dir, "index.php", "a\nb\nc\nd\nE\n")
	if out, errOut, code := run(t, dir, "push", "--yes", h); code != exitDrift {
		t.Fatalf("drift before the pull: %d\n%s\n%s", code, out, errOut)
	}
	if out, errOut, code := run(t, dir, "pull", h); code != 0 {
		t.Fatalf("pull: %d\n%s\n%s", code, out, errOut)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "index.php")); string(b) != "A\nb\nc\nd\nE\n" {
		t.Fatalf("merged %q", b)
	}
	if out, errOut, code := run(t, dir, "push", "--yes", h); code != 0 {
		t.Fatalf("push after pull: %d\n%s\n%s", code, out, errOut)
	}
	if got := srv.get(t, "index.php"); got != "A\nb\nc\nd\nE\n" {
		t.Errorf("server %q", got)
	}
}

func TestReleasePullAndPushOnSSH(t *testing.T) {
	root := testservers.Root(t)
	dir := releaseProject(t, root, "")
	h := "--trust-host-key"
	c := liveClient(t, testservers.SSH, root)
	if err := c.MkdirAll(context.Background(), root+"/shared"); err != nil {
		t.Fatal(err)
	}
	if err := c.Upload(context.Background(), strings.NewReader("APP_KEY=it"), root+"/shared/.env"); err != nil {
		t.Fatal(err)
	}
	commitChange(t, dir, "index.php", "a\nb\nc\nd\ne\n")
	if out, errOut, code := run(t, dir, "push", "--yes", h); code != 0 {
		t.Fatalf("push: %d\n%s\n%s", code, out, errOut)
	}
	// A hot edit through the current link.
	if err := c.Upload(context.Background(), strings.NewReader("A\nb\nc\nd\ne\n"), root+"/current/index.php"); err != nil {
		t.Fatal(err)
	}
	write(t, dir, "index.php", "a\nb\nc\nd\nE\n")
	if out, errOut, code := run(t, dir, "push", "--yes", h); code != exitDrift {
		t.Fatalf("hot edit before the pull: %d\n%s\n%s", code, out, errOut)
	}
	if out, errOut, code := run(t, dir, "pull", h); code != 0 || !strings.Contains(out, "merged  index.php") {
		t.Fatalf("pull: %d\n%s\n%s", code, out, errOut)
	}
	if out, errOut, code := run(t, dir, "push", "--yes", h); code != 0 {
		t.Fatalf("push after pull: %d\n%s\n%s", code, out, errOut)
	}
	if got := c.get(t, "current/index.php"); got != "A\nb\nc\nd\nE\n" {
		t.Errorf("live release %q", got)
	}
}

func TestLiveRecheckStopsThePush(t *testing.T) {
	var s testservers.Server
	for _, srv := range testservers.All {
		if srv.Name == "ftp" {
			s = srv
		}
	}
	dir, root := liveProject(t, s)
	h := "--trust-host-key"
	if out, errOut, code := run(t, dir, "push", "--yes", h, "--all"); code != 0 {
		t.Fatalf("--all: %d\n%s\n%s", code, out, errOut)
	}
	commitChange(t, dir, "index.php", "v2")
	commitChange(t, dir, "new.php", "n")
	srv := liveClient(t, s, root)
	real := testRuntime(t).Dial
	testRuntime(t).Dial = wrapUploads(real, func(p string) {
		if strings.Contains(p, "new.php.hoist-") {
			_ = srv.Upload(context.Background(), strings.NewReader("vZ"), root+"/index.php")
		}
	})
	out, errOut, code := run(t, dir, "push", "--yes", h)
	if code != exitDrift || !strings.Contains(out+errOut, "Stopped before the swap") {
		t.Fatalf("code %d\n%s\n%s", code, out, errOut)
	}
	if got := srv.get(t, "index.php"); got != "vZ" {
		t.Errorf("index.php %q", got)
	}
	es, _ := srv.List(context.Background(), root)
	for _, e := range es {
		if strings.Contains(e.Name, ".hoist-") || e.Name == "new.php" {
			t.Errorf("left on the server: %s", e.Name)
		}
	}
}

// wrapUploads calls on before every upload of the connections dial opens.
func wrapUploads(dial func(context.Context, remote.Options) (remote.Client, error), on func(p string)) func(context.Context, remote.Options) (remote.Client, error) {
	return func(ctx context.Context, o remote.Options) (remote.Client, error) {
		c, err := dial(ctx, o)
		if err != nil {
			return nil, err
		}
		return &remotetest.Faults{Client: c, OnUpload: func(p string) error { on(p); return nil }}, nil
	}
}
