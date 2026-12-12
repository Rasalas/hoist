package theme

import (
	"strings"
	"testing"

	"github.com/charmbracelet/lipgloss"
	"github.com/muesli/termenv"
)

func TestNoColorUsesNoColorEverywhere(t *testing.T) {
	t.Setenv("NO_COLOR", "")
	th := Default()
	if !th.NoColor {
		t.Fatal("empty NO_COLOR must disable colors")
	}
	for name, c := range map[string]lipgloss.TerminalColor{"Primary": th.Palette.Primary, "Danger": th.Palette.Danger, "AddBg": th.Palette.AddBg} {
		if _, ok := c.(lipgloss.NoColor); !ok {
			t.Errorf("%s = %T, want NoColor", name, c)
		}
	}
}

func TestSchemeOverride(t *testing.T) {
	t.Setenv("HOIST_COLOR_SCHEME", "light")
	th := New(Options{})
	if th.NoColor {
		t.Skip("NO_COLOR set in environment")
	}
	if c, ok := th.Palette.Primary.(lipgloss.Color); !ok || c != "#0369A1" {
		t.Errorf("light Primary = %#v", th.Palette.Primary)
	}
	t.Setenv("HOIST_COLOR_SCHEME", "bogus")
	if _, ok := New(Options{}).Palette.Primary.(lipgloss.AdaptiveColor); !ok {
		t.Error("invalid scheme must fall back to adaptive colors")
	}
}

func TestASCIIGlyphs(t *testing.T) {
	t.Setenv("HOIST_ASCII", "1")
	g := Default().Glyphs
	for _, s := range []string{g.Cursor, g.OK, g.Fail, g.Up, g.Removed, g.Bar, g.Rule, g.Sep, g.PasswordMask, g.Checked, g.Partial, g.FolderClosed} {
		for _, r := range s {
			if r > 127 {
				t.Errorf("glyph %q is not ASCII", s)
			}
		}
	}
}

func TestPlainEmitsNoEscapes(t *testing.T) {
	th := New(Options{Plain: true})
	out := th.Styles.BadgeLive.Render("LIVE") + th.Styles.SymAdd.Render("+") + th.Styles.CardLive.Render("x") + th.Styles.ButtonFocus.Render("Upload")
	if strings.Contains(out, "\x1b[") {
		t.Errorf("plain output contains escape codes: %q", out)
	}
	if !strings.Contains(out, "|") || strings.Contains(out, "┃") {
		t.Errorf("plain cards need an ASCII bar: %q", out)
	}
	if !th.ASCII {
		t.Error("plain implies ASCII glyphs")
	}
}

func TestEveryTokenHasBothVariants(t *testing.T) {
	for name, p := range tokens {
		if len(p.light) != 7 || len(p.dark) != 7 {
			t.Errorf("%s: bad hex pair %+v", name, p)
		}
	}
}

func TestThemesKeepTheirOwnProfile(t *testing.T) {
	before := lipgloss.ColorProfile()
	plain := New(Options{Plain: true})
	tc := termenv.TrueColor
	color := New(Options{Scheme: SchemeDark, Fixed: true, Profile: &tc})
	if lipgloss.ColorProfile() != before {
		t.Error("a theme must not change the global color profile")
	}
	if strings.Contains(plain.Styles.SymAdd.Render("+"), "\x1b[") {
		t.Error("plain theme emits escape codes")
	}
	if !strings.Contains(color.Styles.SymAdd.Render("+"), "\x1b[") {
		t.Error("true-color theme emits no escape codes")
	}
}

func TestHighlightCoversTheWholeRow(t *testing.T) {
	for _, c := range []struct {
		name    string
		profile termenv.Profile
		noColor bool
		on      bool
	}{{"true color", termenv.TrueColor, false, true}, {"256 colors", termenv.ANSI256, false, true}, {"16 colors", termenv.ANSI, false, false}, {"NO_COLOR", termenv.TrueColor, true, false}} {
		th := New(Options{Scheme: SchemeDark, Fixed: true, NoColor: c.noColor, Profile: &c.profile})
		s := th.Styles.OK.Render("a") + " b"
		got := th.Highlight(s, 6)
		if !c.on {
			if got != s {
				t.Errorf("%s: %q", c.name, got)
			}
			continue
		}
		// The background starts again after the reset of the styled cell.
		if lipgloss.Width(got) != 6 || strings.Count(got, "48;") != 2 {
			t.Errorf("%s: %q", c.name, got)
		}
	}
}
