package deploy

import (
	"context"
	"errors"
	"testing"

	"github.com/rasalas/hoist/internal/remote/remotetest"
)

// failLink refuses to rename anything onto the docroot after the folder left.
type failLink struct {
	*remotetest.ShellMem
	to string
}

func (f failLink) PosixRename(ctx context.Context, from, to string) error {
	if to == f.to && from != "html.hoist-old-1" {
		return errors.New("permission denied")
	}
	return f.ShellMem.PosixRename(ctx, from, to)
}

func TestConvertDocrootPutsTheFolderBack(t *testing.T) {
	mem := remotetest.NewShellMem(map[string]string{"html/index.html": "old"})
	d := DocrootChange{Path: "html", Link: "/www/current", Aside: "html.hoist-old-1"}
	out := convertDocroot(context.Background(), failLink{mem, "html"}, d, ".html.hoist-x.tmp")
	if out.State != Unchanged || out.Err == nil {
		t.Fatalf("%+v", out)
	}
	if got, _ := mem.Get("html/index.html"); got != "old" {
		t.Errorf("folder not back: %v", mem.Paths())
	}
	if _, ok := mem.Link(".html.hoist-x.tmp"); ok {
		t.Error("temp link left")
	}
}

// Removing the old folder cannot be undone: neither --yes nor a saved plan
// confirms it, only a person.
func TestDocrootRemovalNeedsAPerson(t *testing.T) {
	mem := remotetest.NewShellMem(map[string]string{"www/current/index.php": "v1", "html.hoist-old-1a/index.html": "old"})
	remotetest.NewShell(mem)
	if err := mem.Symlink(context.Background(), "/www/current", "html"); err != nil {
		t.Fatal(err)
	}
	spec := Spec{Target: "t", RemoteRoot: "www", Backups: Backups{Dir: t.TempDir()},
		Docroot: &DocrootChange{Path: "html", Link: "/www/current", Aside: "html.hoist-old-1a", Remove: true}}
	p, err := PrepareDocroot(context.Background(), mem, spec)
	if err != nil {
		t.Fatal(err)
	}
	for _, k := range []ConfirmKind{ConfirmNone, ConfirmYes, ConfirmPlan} {
		if _, err := Authorize(p, Request{Armed: true, Confirm: k, Plan: &SavedPlan{}}); err == nil {
			t.Errorf("confirm %d approved", k)
		}
	}
	appr, err := Authorize(p, Request{Armed: true, Confirm: ConfirmInteractive})
	if err != nil {
		t.Fatal(err)
	}
	if out := Execute(context.Background(), appr, nil); out.State != Complete || len(out.Warnings) > 0 {
		t.Fatalf("%+v", out)
	}
	for _, f := range mem.Paths() {
		if f != "www/current/index.php" {
			t.Errorf("left: %s", f)
		}
	}
	// Not a folder set aside next to the docroot: refused before anything is prepared.
	spec.Docroot = &DocrootChange{Path: "html", Link: "/www/current", Aside: "www", Remove: true}
	var de *DocrootError
	if _, err := PrepareDocroot(context.Background(), mem, spec); !errors.As(err, &de) {
		t.Errorf("www: %v", err)
	}
}
