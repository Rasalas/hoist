package view

import (
	"fmt"
	"strings"
	"testing"
)

func rowPaths(t *Tree, open map[string]bool) []string {
	var out []string
	for _, n := range t.Rows(open) {
		out = append(out, n.Path)
	}
	return out
}

func TestFewFilesStayVisible(t *testing.T) {
	tr := NewTree([]string{"App/Models/A.php", "App/Services/B.php", "CHANGELOG.md", "public/js/app.js"})
	got := strings.Join(rowPaths(tr, tr.Open(20)), " ")
	if got != "App/Models/A.php App/Services/B.php CHANGELOG.md public/js/app.js" {
		t.Errorf("rows = %s", got)
	}
}

func TestLargeFolderCollapsesToItsDeepestCommonFolder(t *testing.T) {
	paths := []string{"App/Models/A.php", "CHANGELOG.md"}
	for i := 0; i < 312; i++ {
		paths = append(paths, fmt.Sprintf("public/dist/assets/chunk-%03d.js", i))
	}
	for i := 0; i < 160; i++ {
		paths = append(paths, fmt.Sprintf("vendor/pkg%d/src/File%d.php", i%7, i))
	}
	tr := NewTree(paths)
	got := rowPaths(tr, tr.Open(20))
	want := []string{"App/Models/A.php", "CHANGELOG.md", "public/dist/assets/"}
	if len(got) > 20 || strings.Join(got[:3], " ") != strings.Join(want, " ") {
		t.Fatalf("rows = %v", got)
	}
	if n := tr.Folder("public/dist/assets/"); n == nil || len(n.Files) != 312 {
		t.Fatalf("public/dist/assets/ should bundle 312 files")
	}
	vendorRows := 0
	for _, p := range got {
		if strings.HasPrefix(p, "vendor/") {
			vendorRows++
		}
	}
	if vendorRows == 0 || vendorRows > 8 {
		t.Errorf("vendor shown as %d rows: %v", vendorRows, got)
	}
}

func TestThousandsOfFilesStayWithinBudget(t *testing.T) {
	var paths []string
	for i := 0; i < 5000; i++ {
		paths = append(paths, fmt.Sprintf("vendor/v%d/p%d/src/F%d.php", i%40, i%13, i))
	}
	tr := NewTree(paths)
	if n := len(tr.Rows(tr.Open(20))); n > 20 || n == 0 {
		t.Errorf("%d rows", n)
	}
	if n := len(tr.Rows(tr.All())); n != 5000 {
		t.Errorf("All() shows %d rows", n)
	}
}
