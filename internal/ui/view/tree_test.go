package view

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/rasalas/hoist/internal/ui/theme"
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

func listed(t *Tree, open map[string]bool) string {
	var out []string
	for _, it := range t.List(open) {
		out = append(out, strings.Repeat("  ", it.Depth)+it.Name())
	}
	return strings.Join(out, "\n")
}

func numbered(format string, n int) []string {
	var out []string
	for i := range n {
		out = append(out, fmt.Sprintf(format, i))
	}
	return out
}

func TestListKeepsOpenFoldersAndNamesContentsRelativeToThem(t *testing.T) {
	tr := NewTree([]string{"a.php", "docs/api/one.md", "docs/guide/x.md", "docs/guide/y.md", "docs/z.md", "lib/pay/src/Client.php"})
	want := "docs/\n  guide/\n    x.md\n    y.md\n  api/one.md\n  z.md\na.php\nlib/pay/src/Client.php"
	if got := listed(tr, tr.All()); got != want {
		t.Errorf("all open:\n%s\nwant\n%s", got, want)
	}
	if got := listed(tr, nil); got != "docs/\na.php\nlib/pay/src/Client.php" {
		t.Errorf("all closed:\n%s", got)
	}
	// A file below folders without a row belongs to the closest one that has one.
	if f := tr.List(tr.All())[4].Node.Folder(); f == nil || f.Path != "docs/" {
		t.Errorf("docs/api/one.md is in %+v", f)
	}
	if f := tr.List(nil)[2].Node.Folder(); f != nil {
		t.Errorf("a lone file is in no folder: %+v", f)
	}
	if it := tr.Flat(); len(it) != 6 || it[1].Name() != "docs/api/one.md" || it[5].Name() != "lib/pay/src/Client.php" {
		t.Errorf("flat: %+v", it)
	}
}

func TestOpenListStaysWithinTheBudget(t *testing.T) {
	paths := slices.Concat(numbered("app/a%d.php", 3), numbered("lang/de/%d.php", 5), numbered("lang/fr/%d.php", 5), numbered("vendor/v%d.php", 300))
	tr := NewTree(paths)
	for _, c := range []struct {
		budget int
		want   string
	}{
		{4, ""}, {7, "lang/"}, {8, "app/ lang/"}, {16, "app/ lang/"}, // de/ and fr/ only together
		{18, "app/ lang/ lang/de/ lang/fr/"}, {1000, "app/ lang/ lang/de/ lang/fr/ vendor/"},
	} {
		open := tr.OpenList(c.budget)
		got := strings.Join(slices.Sorted(maps.Keys(open)), " ")
		if got != c.want {
			t.Errorf("budget %d opens %q, want %q", c.budget, got, c.want)
		}
		if n := len(tr.List(open)); n > max(c.budget, 3) {
			t.Errorf("budget %d: %d rows", c.budget, n)
		}
	}
}

func TestListRowCountsAndSumsWhatIsSelected(t *testing.T) {
	th := theme.New(theme.Options{Plain: true})
	files := []File{{Path: "docs/a.md", Sym: Removed, Del: 7, Lines: true}, {Path: "docs/b.md", Sym: Removed, Del: 10, Lines: true, Off: true, Gone: true},
		{Path: "docs/c.md", Sym: Removed, Del: 20, Lines: true, Drift: "changed"}}
	tr := NewTree([]string{"docs/a.md", "docs/b.md", "docs/c.md"})
	row := func(open bool) (Row, string) {
		r := ListRow(th, files, tr.List(nil)[0], open)
		return r, Columns([]Row{r}, 0).Render(th, r, false)
	}
	if r, s := row(false); s != "> docs/  2 of 3 files  0  -27" || r.Drift == "" {
		t.Errorf("closed %q, drift %q", s, r.Drift)
	}
	if r, s := row(true); s != "v docs/  2 of 3 files  0  -27" || r.Drift != "" { // the rows below say it
		t.Errorf("open %q, drift %q", s, r.Drift)
	}
	files[0].Off, files[2].Off = true, true
	if r, s := row(false); s != "> docs/  3 files  0  -37" || !r.Off {
		t.Errorf("off %q", s)
	}
}

func TestListRowNamesTheFolderFirstWhenNarrow(t *testing.T) {
	th := theme.New(theme.Options{Plain: true})
	tr := NewTree(numbered("app/Billing/Invoices/i%d.php", 12))
	files := make([]File, 12)
	r := ListRow(th, files, tr.List(nil)[0], false)
	for _, c := range []struct {
		w    int
		want string
	}{{40, "> app/Billing/Invoices/  12 files"}, {24, "> .../Invoices/  12 files"}, {18, "> .../Invoices/"}} {
		if got := (Layout{NameW: c.w}).Render(th, r, false); got != c.want {
			t.Errorf("width %d: %q, want %q", c.w, got, c.want)
		}
	}
}
