package deploy

import (
	"context"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/rasalas/hoist/internal/config"
	"github.com/rasalas/hoist/internal/remote/remotetest"
)

func TestIgnoredItemNeedsTheTargetsOwnPattern(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{".gitignore": "*.log\n/site/docs/both.md\n/site/cache/\n"})
	m, err := NewMapper(dir, &config.Target{RemoteRoot: "www", LocalRoot: "site",
		Ignore:  []string{"/docs/", "!/docs/public/", "/Dockerfile", "/vendor/", ".hoist"},
		Include: []string{"/vendor/", "/cache/app.css"}})
	if err != nil {
		t.Fatal(err)
	}
	for p, want := range map[string]bool{
		"site/docs/setup.md":                         true,
		"site/docs/a/b.md":                           true,
		"site/docs/both.md":                          true, // the ignore file matches as well
		"site/Dockerfile":                            true,
		"site/sub/Dockerfile":                        false, // anchored to the local root
		"site/Docs/setup.md":                         false, // patterns are case-sensitive
		"site/index.php":                             false,
		"site/error.log":                             false, // only the ignore file
		"site/cache/app.css":                         false, // included
		"site/vendor/lib.php":                        false, // an include pattern names it
		"docs/setup.md":                              false, // outside the local root
		"site/.hoist/config.toml":                    false,
		"site/docs/.a.md.hoist-0011223344556677.tmp": false,
	} {
		it, ok := m.IgnoredItem(filepath.Join(dir, filepath.FromSlash(p)))
		if ok != want {
			t.Errorf("%s: candidate %v, want %v", p, ok, want)
		}
		if ok && (it.Op != Delete || !it.Ignored || "site/"+it.Rel != p || it.Remote != "www/"+it.Rel) {
			t.Errorf("%s: item %+v", p, it)
		}
	}
}

func ignDel(rel string) Item {
	it := del(rel)
	it.Ignored = true
	return it
}

func TestFindIgnoredNamesOnlyWhatGitKnows(t *testing.T) {
	t.Parallel()
	srv := remotetest.NewMem(map[string]string{
		"www/docs/setup.md": "s", "www/docs/adr/1.md": "1", "www/docs/uploads/scan.pdf": "p", "www/docs/note.txt": "n",
		"www/.env": "secret", "www/index.php": "i", "www/Dockerfile": "d", "www/DOCS/intern.md": "x",
	})
	got, err := FindIgnored(context.Background(), srv, IgnoredSearch{Root: "www",
		Candidates: []Item{ignDel("docs/setup.md"), ignDel("docs/adr/1.md"), ignDel("docs/intern.md"), ignDel("Dockerfile"), ignDel("docker/app.yml")},
		Matches:    func(rel string) bool { return rel == ".env" || rel == "docs/note.txt" }})
	if err != nil {
		t.Fatal(err)
	}
	// DOCS/intern.md is not docs/intern.md.
	if want := []string{"Dockerfile", "docs/adr/1.md", "docs/setup.md"}; !reflect.DeepEqual(rels(got.Found), want) {
		t.Errorf("found %v, want %v", rels(got.Found), want)
	}
	if got.Others != 2 || len(got.Clashes) != 0 || got.Found[0].Size != 1 {
		t.Errorf("others %d, clashes %v, size %d", got.Others, got.Clashes, got.Found[0].Size)
	}
}

func TestFindIgnoredKeepsADeployedFileInAnotherCase(t *testing.T) {
	t.Parallel()
	s := IgnoredSearch{Root: "www", Candidates: []Item{ignDel("Docs/a.md")}, Deployed: []string{"docs/a.md", "docs/b.md"}}

	// The server folds case: one file answers to both names, listed under the first it got.
	one := folding{remotetest.NewMem(map[string]string{"www/Docs/a.md": "deployed"})}
	got, err := FindIgnored(context.Background(), one, s)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Found) != 0 || !reflect.DeepEqual(got.Clashes, []CaseClash{{"Docs/a.md", "docs/a.md"}}) {
		t.Errorf("folding server: found %v, clashes %v", rels(got.Found), got.Clashes)
	}
	other := folding{remotetest.NewMem(map[string]string{"www/docs/a.md": "deployed"})}
	if got, err = FindIgnored(context.Background(), other, s); err != nil || len(got.Found) != 0 || len(got.Clashes) != 0 {
		t.Errorf("listed as the deployed file: %+v, %v", got, err)
	}

	for name, files := range map[string]map[string]string{
		"two files":        {"www/Docs/a.md": "ignored", "www/docs/a.md": "deployed"},
		"the other absent": {"www/Docs/a.md": "ignored", "www/docs/b.md": "x"},
	} {
		got, err := FindIgnored(context.Background(), remotetest.NewMem(files), s)
		if err != nil || !reflect.DeepEqual(rels(got.Found), []string{"Docs/a.md"}) || len(got.Clashes) != 0 {
			t.Errorf("%s: %+v, %v", name, got, err)
		}
	}
}

func TestGoneCopiesNeedAPerson(t *testing.T) {
	t.Parallel()
	gone := ignDel("docs/old.md")
	gone.Gone = true
	_, p := pruneFixture(t, map[string]string{"www/docs/old.md": "o", "www/docs/new.md": "n"}, ignDel("docs/new.md"), gone)
	a, err := Authorize(p, all(p, ConfirmYes))
	if err != nil {
		t.Fatal(err)
	}
	if _, dels := a.Selection(); !reflect.DeepEqual(rels(dels), []string{"docs/new.md"}) {
		t.Errorf("--yes deletes %v", rels(dels))
	}
	if a, err = Authorize(p, all(p, ConfirmInteractive)); err != nil {
		t.Fatal(err)
	}
	if _, dels := a.Selection(); len(dels) != 2 || !reflect.DeepEqual(a.PruneDirs(), []string{"www/docs"}) {
		t.Errorf("a person deletes %v, folders %v", rels(dels), a.PruneDirs())
	}
}

func TestFolderKeptByAPlaceholderStays(t *testing.T) {
	t.Parallel()
	_, p := pruneFixture(t, map[string]string{"www/var/cache/.gitkeep": "", "www/docs/a/x.md": "x"}, ignDel("var/cache/.gitkeep"), ignDel("docs/a/x.md"))
	if got, want := p.EmptiedDirs(nil, p.Deletes()), []string{"www/docs/a", "www/docs"}; !reflect.DeepEqual(got, want) {
		t.Errorf("emptied %v, want %v", got, want)
	}
}

func TestEarlierVersionsAreExpected(t *testing.T) {
	t.Parallel()
	base := func(Item) (Expect, error) {
		e := ExpectContent([]byte("three\nlines\n"))
		e.Differs = "in no commit"
		e.Earlier = func(match func([]byte) bool) error {
			for _, v := range []string{"two\nlines\n", "one\nline\n", "bin\x00\n"} {
				if match([]byte(v)) {
					break
				}
			}
			return nil
		}
		return e, nil
	}
	for content, want := range map[string]struct{ drift, eol string }{
		"three\nlines\n":   {},
		"one\nline\n":      {},
		"one\r\nline\r\n":  {"", "CRLF"},
		"one\nline\nhot\n": {"in no commit", ""},
		"bin\x00\r\n":      {"in no commit", ""},
	} {
		f := newFixture(t, nil, map[string]string{"www/docs/a.md": content})
		in, err := Inspect(context.Background(), f.srv, "www", []Item{ignDel("docs/a.md")}, base, f.backup, nil)
		if err != nil {
			t.Fatal(err)
		}
		if st := in.States[0]; st.Drift != want.drift || st.LineEndings != want.eol {
			t.Errorf("%q: drift %q, line endings %q", content, st.Drift, st.LineEndings)
		}
	}
}
