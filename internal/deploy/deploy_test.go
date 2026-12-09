package deploy

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/rasalas/hoist/internal/config"
	"github.com/rasalas/hoist/internal/gitdiff"
	"github.com/rasalas/hoist/internal/remote"
)

func writeFiles(t *testing.T, root string, files map[string]string) {
	t.Helper()
	for name, content := range files {
		p := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func rels(items []Item) []string {
	out := []string{}
	for _, it := range items {
		out = append(out, it.Rel)
	}
	return out
}

func TestFromChangesWithContextAndIgnores(t *testing.T) {
	root := t.TempDir()
	writeFiles(t, root, map[string]string{
		".gitignore":            "*.log\n",
		"public/index.php":      "12345",
		"public/new/name.php":   "x",
		"public/debug.log":      "x",
		"public/tests/a.php":    "x",
		"src/outside.php":       "x",
		"public/.vscode/x.json": "x",
		"public/.htaccess":      "x",
	})
	tg := &config.Target{Protocol: config.SFTP, RemoteRoot: "/var/www", LocalRoot: "public", Ignore: []string{"/tests"}}
	m, err := NewMapper(root, tg)
	if err != nil {
		t.Fatal(err)
	}
	p := m.FromChanges(root, []gitdiff.Change{
		{Kind: gitdiff.Modified, Path: "public/index.php"},
		{Kind: gitdiff.Added, Path: "public/.htaccess"},
		{Kind: gitdiff.Renamed, Path: "public/new/name.php", OldPath: "public/old/name.php"},
		{Kind: gitdiff.Deleted, Path: "public/gone.php"},
		{Kind: gitdiff.Deleted, Path: "public/tests/old.php"},
		{Kind: gitdiff.Modified, Path: "public/debug.log"},
		{Kind: gitdiff.Modified, Path: "public/tests/a.php"},
		{Kind: gitdiff.Modified, Path: "public/.vscode/x.json"},
		{Kind: gitdiff.Modified, Path: "src/outside.php"},
		{Kind: gitdiff.Modified, Path: "public/missing.php"},
	})
	if got, want := rels(p.Uploads), []string{".htaccess", "index.php", "new/name.php"}; !reflect.DeepEqual(got, want) {
		t.Errorf("uploads = %v, want %v", got, want)
	}
	if got, want := rels(p.Deletes), []string{"gone.php", "old/name.php"}; !reflect.DeepEqual(got, want) {
		t.Errorf("deletes = %v, want %v", got, want)
	}
	if p.Uploads[1].Remote != "/var/www/index.php" || p.Uploads[1].Size != 5 {
		t.Errorf("index.php item = %+v", p.Uploads[1])
	}
	if p.Uploads[2].OldRel != "old/name.php" || p.Uploads[2].Kind != gitdiff.Renamed {
		t.Errorf("rename item = %+v", p.Uploads[2])
	}
	reasons := map[string]string{}
	for _, s := range p.Skipped {
		reasons[s.Path] = s.Reason
	}
	want := map[string]string{
		"public/debug.log":      "ignored",
		"public/tests/a.php":    "ignored",
		"public/tests/old.php":  "ignored",
		"public/.vscode/x.json": "ignored",
		"src/outside.php":       "outside local root",
		"public/missing.php":    "missing in working tree",
	}
	if !reflect.DeepEqual(reasons, want) {
		t.Errorf("skipped = %v", reasons)
	}
}

func TestCustomIgnoreFile(t *testing.T) {
	root := t.TempDir()
	writeFiles(t, root, map[string]string{".gitignore": "*.php\n", ".deployignore": "*.md\n", "a.php": "x", "b.md": "x"})
	m, err := NewMapper(root, &config.Target{IgnoreFile: ".deployignore"})
	if err != nil {
		t.Fatal(err)
	}
	p := m.FromChanges(root, []gitdiff.Change{{Kind: gitdiff.Added, Path: "a.php"}, {Kind: gitdiff.Added, Path: "b.md"}})
	if got := rels(p.Uploads); !reflect.DeepEqual(got, []string{"a.php"}) {
		t.Errorf("uploads = %v", got)
	}
}

func TestFromPathsAndRestrict(t *testing.T) {
	root := t.TempDir()
	writeFiles(t, root, map[string]string{
		".gitignore":           "node_modules/\n",
		"theme/style.css":      "x",
		"theme/js/app.js":      "x",
		"theme/node_modules/x": "x",
		"index.php":            "x",
		".hoist/config.toml":   "x",
	})
	m, err := NewMapper(root, &config.Target{RemoteRoot: "htdocs"})
	if err != nil {
		t.Fatal(err)
	}
	p, err := m.FromPaths([]string{filepath.Join(root, "theme"), filepath.Join(root, "index.php"), filepath.Join(root, "theme/style.css")})
	if err != nil {
		t.Fatal(err)
	}
	if got, want := rels(p.Uploads), []string{"index.php", "theme/js/app.js", "theme/style.css"}; !reflect.DeepEqual(got, want) {
		t.Errorf("uploads = %v, want %v", got, want)
	}
	if p.Uploads[0].Remote != "htdocs/index.php" {
		t.Errorf("relative remote root: %q", p.Uploads[0].Remote)
	}
	if _, err := m.FromPaths([]string{filepath.Join(root, "nope")}); err == nil {
		t.Error("expected error for missing path")
	}
	if p2, _ := m.FromPaths([]string{filepath.Join(root, ".hoist")}); len(p2.Uploads) != 0 {
		t.Error(".hoist must never be uploaded")
	}

	restricted, err := m.Restrict(Plan{
		Uploads: []Item{{Rel: "theme/style.css"}, {Rel: "themes/x"}, {Rel: "index.php"}},
		Deletes: []Item{{Rel: "theme/old.css"}},
	}, []string{filepath.Join(root, "theme")})
	if err != nil {
		t.Fatal(err)
	}
	if got := rels(restricted.Uploads); !reflect.DeepEqual(got, []string{"theme/style.css"}) || len(restricted.Deletes) != 1 {
		t.Errorf("restricted = %+v", restricted)
	}
}

func TestIncludeWinsOverIgnoreFileOnly(t *testing.T) {
	root := t.TempDir()
	writeFiles(t, root, map[string]string{
		".gitignore":               "vendor/\ndist/\n.env.production\nnode_modules/\n*.log\n",
		"index.php":                "x",
		"vendor/autoload.php":      "x",
		"vendor/acme/lib/a.php":    "x",
		"vendor/acme/lib/tests/t":  "x",
		"dist/app.js":              "x",
		"dist/debug.log":           "x",
		".env.production":          "x",
		"node_modules/x/index.js":  "x",
		".hoist/config.local.toml": "x",
		"debug.log":                "x",
	})
	tg := &config.Target{
		Include: []string{"vendor/**", "/dist", ".env.production", ".hoist/**"},
		Ignore:  []string{"tests/", "dist/*.log"},
	}
	m, err := NewMapper(root, tg)
	if err != nil {
		t.Fatal(err)
	}
	p, err := m.All()
	if err != nil {
		t.Fatal(err)
	}
	want := []string{".env.production", ".gitignore", "dist/app.js", "index.php", "vendor/acme/lib/a.php", "vendor/autoload.php"}
	if got := rels(p.Uploads); !reflect.DeepEqual(got, want) {
		t.Errorf("uploads = %v, want %v", got, want)
	}
	// Explicit paths and git changes use the same rule.
	p, _ = m.FromPaths([]string{filepath.Join(root, "vendor/autoload.php"), filepath.Join(root, "debug.log")})
	if got := rels(p.Uploads); !reflect.DeepEqual(got, []string{"vendor/autoload.php"}) || len(p.Skipped) != 1 {
		t.Errorf("explicit = %v skipped %v", got, p.Skipped)
	}
	p = m.FromChanges(root, []gitdiff.Change{{Kind: gitdiff.Modified, Path: ".env.production"}, {Kind: gitdiff.Modified, Path: "debug.log"}})
	if got := rels(p.Uploads); !reflect.DeepEqual(got, []string{".env.production"}) {
		t.Errorf("changes = %v", got)
	}
}

func TestIncludeWalkSkipsUnrelatedIgnoredDirs(t *testing.T) {
	cases := []struct {
		pattern, dir string
		enter        bool
	}{
		{"vendor/**", "vendor", true},
		{"vendor/**", "node_modules", false},
		{"wp-content/plugins/*/dist/**", "wp-content", true},
		{"wp-content/plugins/*/dist/**", "wp-content/plugins/x", true},
		{"wp-content/plugins/*/dist/**", "cache", false},
		{"*.min.js", "node_modules", true}, // unanchored: may match anywhere
	}
	for _, c := range cases {
		root := t.TempDir()
		writeFiles(t, root, map[string]string{".gitignore": c.dir + "/\n"})
		m, err := NewMapper(root, &config.Target{Include: []string{c.pattern}})
		if err != nil {
			t.Fatal(err)
		}
		if got := m.enter(filepath.Join(root, c.dir)); got != c.enter {
			t.Errorf("include %q, dir %q: enter = %v", c.pattern, c.dir, got)
		}
	}
}

// memClient is an in-memory remote.Client.
type memClient struct {
	files   map[string]string
	dirs    map[string]bool
	failOn  string
	removed []string
}

func (m *memClient) List(string) ([]remote.Entry, error) { return nil, nil }
func (m *memClient) Stat(string) (remote.Entry, error)   { return remote.Entry{}, nil }
func (m *memClient) MkdirAll(dir string) error           { m.dirs[dir] = true; return nil }
func (m *memClient) Upload(r io.Reader, p string, temp bool) error {
	if p == m.failOn {
		return errors.New("permission denied")
	}
	b, err := io.ReadAll(r)
	m.files[p] = string(b)
	return err
}
func (m *memClient) Download(string, io.Writer, int64) error { return nil }
func (m *memClient) Remove(p string) error {
	if p == m.failOn {
		return &fs.PathError{Op: "remove", Path: p, Err: fs.ErrNotExist}
	}
	m.removed = append(m.removed, p)
	return nil
}
func (m *memClient) Rename(string, string) error { return nil }
func (m *memClient) RemoveDir(string) error      { return nil }
func (m *memClient) Close() error                { return nil }
func (m *memClient) Security() string            { return "mem" }
func (m *memClient) Plaintext() bool             { return false }

func TestRunReportsPerItemAndContinuesAfterFailure(t *testing.T) {
	root := t.TempDir()
	writeFiles(t, root, map[string]string{"a.php": "aaa", "b.php": "bb", "c.php": "c"})
	items := []Item{
		{Op: Upload, Rel: "a.php", Local: filepath.Join(root, "a.php"), Remote: "/w/x/a.php", Size: 3},
		{Op: Upload, Rel: "b.php", Local: filepath.Join(root, "b.php"), Remote: "/w/b.php", Size: 2},
		{Op: Upload, Rel: "c.php", Local: filepath.Join(root, "c.php"), Remote: "/w/c.php", Size: 1},
		{Op: Delete, Rel: "d.php", Remote: "/w/d.php"},
	}
	mc := &memClient{files: map[string]string{}, dirs: map[string]bool{}, failOn: "/w/b.php"}
	var progress []int64
	rs := Run(context.Background(), mc, items, true, func(e Event) {
		if e.Index == 0 && e.Status == Running && e.Bytes > 0 {
			progress = append(progress, e.Bytes)
		}
	})
	s := Summarize(rs)
	if s.Uploaded != 2 || s.Deleted != 1 || s.Failed != 1 || s.OK() || s.Bytes != 4 {
		t.Errorf("summary = %+v", s)
	}
	if mc.files["/w/x/a.php"] != "aaa" || !mc.dirs["/w/x"] || !reflect.DeepEqual(mc.removed, []string{"/w/d.php"}) {
		t.Errorf("client state = %+v", mc)
	}
	if rs[1].Err == nil || !strings.Contains(rs[1].Err.Error(), "permission denied") {
		t.Errorf("failure not reported: %+v", rs[1])
	}
	if len(progress) == 0 || progress[len(progress)-1] != 3 {
		t.Errorf("progress = %v", progress)
	}
}

func TestRunStopsAfterCancel(t *testing.T) {
	root := t.TempDir()
	writeFiles(t, root, map[string]string{"a": "a", "b": "b"})
	ctx, cancel := context.WithCancel(context.Background())
	mc := &memClient{files: map[string]string{}, dirs: map[string]bool{}}
	items := []Item{
		{Op: Upload, Local: filepath.Join(root, "a"), Remote: "a"},
		{Op: Upload, Local: filepath.Join(root, "b"), Remote: "b"},
	}
	rs := Run(ctx, mc, items, false, func(e Event) {
		if e.Index == 0 && e.Status == Done {
			cancel()
		}
	})
	if rs[0].Status != Done || rs[1].Status != Skipped || Summarize(rs).OK() {
		t.Errorf("results = %+v", rs)
	}
}

func TestDeleteOfMissingFileSucceeds(t *testing.T) {
	mc := &memClient{files: map[string]string{}, dirs: map[string]bool{}, failOn: "/w/gone.php"}
	rs := Run(context.Background(), mc, []Item{{Op: Delete, Remote: "/w/gone.php"}}, false, nil)
	if rs[0].Status != Done {
		t.Fatalf("result = %+v", rs[0])
	}
}
