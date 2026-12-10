package deploy

import (
	"context"
	"io"
	"strings"
	"testing"

	"github.com/rasalas/hoist/internal/config"
	"github.com/rasalas/hoist/internal/gitdiff"
	"github.com/rasalas/hoist/internal/remote"
	"github.com/rasalas/hoist/internal/remote/remotetest"
)

func TestFromChangesPairsCaseOnlyRenames(t *testing.T) {
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{"foo.php": "x", "b.php": "y"})
	m, err := NewMapper(dir, &config.Target{RemoteRoot: "www"})
	if err != nil {
		t.Fatal(err)
	}
	p := m.FromChanges(dir, []gitdiff.Change{
		{Kind: gitdiff.Renamed, Path: "foo.php", OldPath: "Foo.php"},
		{Kind: gitdiff.Renamed, Path: "b.php", OldPath: "a.php"},
	})
	got := map[string]string{}
	for _, d := range p.Deletes {
		got[d.Rel] = d.CaseOf
	}
	if got["Foo.php"] != "foo.php" || got["a.php"] != "" || len(got) != 2 {
		t.Fatalf("deletes %+v", p.Deletes)
	}
}

func caseSpec(f *fixture, ups, dels []Item) Spec {
	return Spec{Kind: KindDeploy, Target: "t", RemoteRoot: "www", Temp: true, Backups: Backups{Dir: f.t.TempDir()}, Uploads: ups, Deletes: dels}
}

func TestCaseRenameDeleteRunsWithoutArming(t *testing.T) {
	f := newFixture(t, map[string]string{"foo.php": "new", "x.php": "x"}, map[string]string{"www/Foo.php": "old", "www/gone.php": "g"})
	up := f.up("foo.php", gitdiff.Renamed)
	pair := del("Foo.php")
	pair.CaseOf = "foo.php"
	p, err := Prepare(context.Background(), f.srv, caseSpec(f, []Item{up, f.up("x.php", gitdiff.Added)}, []Item{pair, del("gone.php")}), nil)
	if err != nil {
		t.Fatal(err)
	}
	a, err := Authorize(p, Request{Uploads: p.Uploads(), Deletes: p.Deletes(), Confirm: ConfirmYes})
	if err != nil {
		t.Fatal(err)
	}
	if _, dels := a.Selection(); len(dels) != 1 || dels[0].Rel != "Foo.php" {
		t.Fatalf("deletes %+v", dels)
	}
	if out := Execute(context.Background(), a, nil); out.State != Complete {
		t.Fatalf("%+v", out)
	}
	files := f.files()
	if _, ok := files["www/Foo.php"]; ok || files["www/foo.php"] != "new" || files["www/gone.php"] != "g" {
		t.Errorf("server %v", files)
	}
	if st := p.State(pair); st.Saved == "" {
		t.Error("the old name was not backed up")
	}
}

func TestCaseRenameDeleteNeedsItsUpload(t *testing.T) {
	f := newFixture(t, map[string]string{"foo.php": "new", "x.php": "x"}, map[string]string{"www/Foo.php": "old"})
	pair := del("Foo.php")
	pair.CaseOf = "foo.php"
	p, err := Prepare(context.Background(), f.srv, caseSpec(f, []Item{f.up("foo.php", gitdiff.Renamed), f.up("x.php", gitdiff.Added)}, []Item{pair}), nil)
	if err != nil {
		t.Fatal(err)
	}
	ch, err := p.Check(Request{Uploads: p.Uploads()[1:], Deletes: p.Deletes(), Armed: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(ch.Deletes) != 0 {
		t.Fatalf("delete without its upload: %+v", ch.Deletes)
	}
}

func TestStaleCaseTwinOnTheServerIsPaired(t *testing.T) {
	f := newFixture(t, map[string]string{"foo.php": "new", "Bar.php": "b", "bar.php": "b2"},
		map[string]string{"www/Foo.php": "old", "www/BAR.php": "x", "www/bar.php": "y"})
	spec := caseSpec(f, []Item{f.up("foo.php", gitdiff.Modified), f.up("bar.php", gitdiff.Modified)}, nil)
	spec.CaseTwin = func(rel string) bool { return rel == "Foo.php" } // BAR.php is still local, say
	p, err := Prepare(context.Background(), f.srv, spec, nil)
	if err != nil {
		t.Fatal(err)
	}
	if d := p.Deletes(); len(d) != 1 || d[0].Rel != "Foo.php" || d[0].CaseOf != "foo.php" {
		t.Fatalf("deletes %+v", d)
	}
	if c := p.CaseClashes(); len(c) != 1 || c[0] != "BAR.php and bar.php" {
		t.Errorf("clashes %v", c)
	}
	a, err := Authorize(p, Request{Uploads: p.Uploads(), Deletes: p.Deletes(), Confirm: ConfirmYes})
	if err != nil {
		t.Fatal(err)
	}
	if out := Execute(context.Background(), a, nil); out.State != Complete {
		t.Fatalf("%+v", out)
	}
	if _, ok := f.files()["www/Foo.php"]; ok {
		t.Error("Foo.php is still there")
	}
}

func TestNoTwinWithoutCaseTwin(t *testing.T) {
	f := newFixture(t, map[string]string{"foo.php": "new"}, map[string]string{"www/Foo.php": "old"})
	p, err := Prepare(context.Background(), f.srv, caseSpec(f, []Item{f.up("foo.php", gitdiff.Modified)}, nil), nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Deletes()) != 0 || len(p.CaseClashes()) != 1 {
		t.Fatalf("deletes %+v clashes %v", p.Deletes(), p.CaseClashes())
	}
}

// folding is a server that matches names case-insensitively, like a
// Windows host: the old name and the new one are the same file.
type folding struct{ *remotetest.Mem }

func (f folding) canon(p string) string {
	for _, have := range f.Paths() {
		if strings.EqualFold(have, p) {
			return have
		}
	}
	return p
}

func (f folding) Stat(ctx context.Context, p string) (remote.Entry, error) {
	return f.Mem.Stat(ctx, f.canon(p))
}
func (f folding) Download(ctx context.Context, p string, w io.Writer, n int64) error {
	return f.Mem.Download(ctx, f.canon(p), w, n)
}
func (f folding) Upload(ctx context.Context, r io.Reader, p string) error {
	return f.Mem.Upload(ctx, r, f.canon(p))
}
func (f folding) Remove(ctx context.Context, p string) error { return f.Mem.Remove(ctx, f.canon(p)) }
func (f folding) Rename(ctx context.Context, from, to string) error {
	return f.Mem.Rename(ctx, f.canon(from), f.canon(to))
}

func TestCaseRenameKeepsTheFileOnACaseFoldingServer(t *testing.T) {
	f := newFixture(t, map[string]string{"foo.php": "new"}, map[string]string{"www/Foo.php": "old"})
	srv := folding{f.srv}
	pair := del("Foo.php")
	pair.CaseOf = "foo.php"
	p, err := Prepare(context.Background(), srv, caseSpec(f, []Item{f.up("foo.php", gitdiff.Renamed)}, []Item{pair}), nil)
	if err != nil {
		t.Fatal(err)
	}
	a, err := Authorize(p, Request{Uploads: p.Uploads(), Deletes: p.Deletes(), Confirm: ConfirmYes, Force: true})
	if err != nil {
		t.Fatal(err)
	}
	out := Execute(context.Background(), a, nil)
	if out.State != Complete {
		t.Fatalf("%+v", out)
	}
	files := f.files()
	if len(files) == 0 {
		t.Fatal("the file is gone")
	}
	for p, c := range files {
		if strings.EqualFold(p, "www/foo.php") && c != "new" {
			t.Errorf("%s = %q", p, c)
		}
	}
	if len(out.Warnings) == 0 || !strings.Contains(out.Warnings[0], "same file") {
		t.Errorf("warnings %v", out.Warnings)
	}
}
