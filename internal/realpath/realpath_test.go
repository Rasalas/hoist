package realpath

import (
	"os"
	"path/filepath"
	"testing"
)

func TestResolvesLinkedFolders(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	real := filepath.Join(root, "real")
	if err := os.MkdirAll(filepath.Join(real, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(real, "a.txt"), []byte("a"), 0o644)
	link := filepath.Join(root, "link")
	if err := os.Symlink(real, link); err != nil {
		t.Skipf("no symlinks here: %v", err)
	}
	os.Symlink("a.txt", filepath.Join(real, "b.txt"))
	cases := []struct{ got, want string }{
		{Dir(link), real},
		{Dir(filepath.Join(link, "missing", "deeper")), filepath.Join(real, "missing", "deeper")},
		{Path(filepath.Join(link, "a.txt")), filepath.Join(real, "a.txt")},
		{Path(filepath.Join(link, "gone.txt")), filepath.Join(real, "gone.txt")},
		{Path(filepath.Join(link, "sub")), filepath.Join(real, "sub")},
		{Path(link), link},
		// A link to a file inside the project stays a link.
		{Path(filepath.Join(link, "b.txt")), filepath.Join(real, "b.txt")},
	}
	for i, c := range cases {
		if c.got != c.want {
			t.Errorf("%d: got %s, want %s", i, c.got, c.want)
		}
	}
}
