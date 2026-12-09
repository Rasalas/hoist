package ignore

import (
	"os"
	"path/filepath"
	"testing"
)

func TestMatch(t *testing.T) {
	root := "/proj"
	m := New(root)
	m.Add(root,
		"# comment",
		"",
		"*.log",
		"!keep.log",
		"/vendor/",
		"cache/",
		"docs/*.md",
		"**/tmp/**",
		"build",
		"a/**/z.txt",
		`\#literal`,
		"file[0-9].txt",
	)
	cases := []struct {
		path  string
		isDir bool
		want  bool
	}{
		{".git/config", false, true},
		{"sub/.git", true, true},
		{".vscode/sftp.json", false, true},
		{".hoist/config.toml", false, true},
		{"sub/.hoist/backups/x", false, true},
		{"hoist.toml", false, false},
		{"error.log", false, true},
		{"deep/dir/error.log", false, true},
		{"keep.log", false, false},
		{"vendor/autoload.php", false, true},
		{"src/vendor/x.php", false, false},
		{"cache", true, true},
		{"cache", false, false},
		{"app/cache/file.php", false, true},
		{"docs/readme.md", false, true},
		{"docs/sub/readme.md", false, false},
		{"x/tmp/y/z", false, true},
		{"build", false, true},
		{"src/build/out.js", false, true},
		{"a/z.txt", false, true},
		{"a/b/c/z.txt", false, true},
		{"#literal", false, true},
		{"file7.txt", false, true},
		{"fileX.txt", false, false},
		{"index.php", false, false},
	}
	for _, c := range cases {
		got := m.Match(filepath.Join(root, c.path), c.isDir)
		if got != c.want {
			t.Errorf("Match(%q, dir=%v) = %v, want %v", c.path, c.isDir, got, c.want)
		}
	}
}

func TestNegationCannotReincludeUnderIgnoredDir(t *testing.T) {
	m := &Matcher{}
	m.Add("/p", "logs/", "!logs/keep.txt")
	if !m.Match("/p/logs/keep.txt", false) {
		t.Fatal("file under ignored directory must stay ignored")
	}
}

func TestAddFileRelativeToItsDirectory(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, ".gitignore"), []byte("/public/cache\n*.bak\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	m := &Matcher{}
	if err := m.AddFile(filepath.Join(dir, ".gitignore")); err != nil {
		t.Fatal(err)
	}
	if !m.Match(filepath.Join(dir, "public/cache/a.php"), false) {
		t.Error("anchored pattern from file should match")
	}
	if m.Match(filepath.Join(dir, "cache/a.php"), false) {
		t.Error("anchored pattern must not match elsewhere")
	}
	if err := m.AddFile(filepath.Join(dir, "missing")); err != nil {
		t.Errorf("missing file should be ignored, got %v", err)
	}
}
