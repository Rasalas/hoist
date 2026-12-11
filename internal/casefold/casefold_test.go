package casefold

import (
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestNamesKeepReadablePathsAndHashCollisions(t *testing.T) {
	got := Names([]string{"Foo.php", "foo.php", "a/b.txt", "A", "x/y", "X/Y/z"})
	want := []string{"files/Foo.php", "", "files/a/b.txt", "", "files/x/y", ""}
	for i, w := range want {
		if w == "" {
			if !strings.HasPrefix(got[i], "case/") || len(got[i]) != len("case/")+64 {
				t.Errorf("%d: %q, want a case/ name", i, got[i])
			}
			continue
		}
		if got[i] != w {
			t.Errorf("%d: %q, want %q", i, got[i], w)
		}
	}
	if got[1] == got[3] {
		t.Error("different paths need different case/ names")
	}
}

func TestNamesHashPathsThatWouldLeaveTheFolder(t *testing.T) {
	bad := `..\..\escape.php`
	if runtime.GOOS != "windows" {
		bad = "NUL" // only Windows reserves names; elsewhere every cleaned path is local
		if filepath.IsLocal(bad) {
			t.Skip("every cleaned slash path is a local name here")
		}
	}
	got := Names([]string{"ok.php", bad})
	if got[0] != "files/ok.php" {
		t.Errorf("ok.php: %q", got[0])
	}
	if !strings.HasPrefix(got[1], "case/") {
		t.Errorf("%s: %q, want a case/ name", bad, got[1])
	}
}
