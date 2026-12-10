package view

import (
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/charmbracelet/lipgloss"
	"github.com/muesli/termenv"
	"github.com/rasalas/hoist/internal/ui/theme"
)

func TestDump(t *testing.T) {
	if os.Getenv("DUMP") == "" {
		t.Skip()
	}
	lipgloss.SetColorProfile(termenv.TrueColor)
	th := theme.New(theme.Options{Scheme: theme.SchemeDark, Fixed: true})
	files := []File{
		{Path: "App/Controllers/Admin/InvoiceCsv.php", Sym: Modified, Add: 1, Del: 6, Lines: true, Size: 4000},
		{Path: "App/Controllers/Anmeldung.php", Sym: Modified, Add: 1, Lines: true, Size: 3000},
		{Path: "App/Models/Registration.php", Sym: Modified, Add: 20, Lines: true, Size: 9000, Drift: "changed on the server since 4e1d9a2"},
		{Path: "App/Services/Invoice.php", Sym: Added, Add: 184, Lines: true, Size: 7000},
		{Path: "CHANGELOG.md", Sym: Modified, Add: 31, Lines: true, Size: 7000},
	}
	for i := 0; i < 160; i++ {
		files = append(files, File{Path: fmt.Sprintf("vendor/pkg%d/src/F%d.php", i%3, i), Sym: Added, Size: 12000, Include: true})
	}
	p := Plan{Title: "Plan", Meta: []string{"4e1d9a2..a7c35e8", "10 commits", Summary(th, files)}, Files: files,
		Deletes: []File{{Path: "public/js/kita-old.js", Sym: Removed, Del: 40, Lines: true, Off: true}}, DeleteNote: "stays on the server · d deletes it too"}
	fmt.Println(Header(th, "push", "acme-shop · main", 100))
	fmt.Println()
	fmt.Println(TargetCard(th, Target{Live: true, Env: "LIVE", Name: "production", URL: "ftp://web%40acme-shop.invalid@192.0.2.10:21/httpdocs", Source: ".vscode/sftp.json",
		Status: []Part{OK(th, "signed in (Keychain)"), Warn(th, "TLS not verified"), Muted("deployed 4e1d9a2 · 2026-12-01 by tbuck")}}, 80))
	fmt.Println()
	fmt.Println(PlanCard(th, p, 80))
	fmt.Println()
	fmt.Println("  " + strings.Join(Question(th, "Upload 165 files to production?", "LIVE · backup and rollback ready", 78), "\n  "))
	fmt.Println("  " + Buttons(th, []Button{{Label: "Upload"}, {Label: "Cancel"}}, 0))
	fmt.Println()
	fmt.Println("  " + Hint(th, 78, "enter", "upload", "esc", "cancel", "↑", "pick files", "v", "all files", "d", "deletes"))
}
