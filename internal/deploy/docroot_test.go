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
