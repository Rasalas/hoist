package casefold

import (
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
