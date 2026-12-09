// Package theme holds every color, glyph and Lip Gloss style hoist uses.
// Screens must not hardcode colors or ANSI codes; see DESIGN.md §5.
package theme

import (
	"os"
	"strings"

	"github.com/charmbracelet/lipgloss"
)

// Scheme selects light or dark colors.
type Scheme int

const (
	SchemeAuto Scheme = iota
	SchemeLight
	SchemeDark
)

// pair is a light/dark hex pair.
type pair struct{ light, dark string }

// Palette holds the semantic color tokens from DESIGN.md §2.1.
type Palette struct {
	Primary, OnPrimary                lipgloss.TerminalColor
	Accent, OnAccent                  lipgloss.TerminalColor
	Danger, OnDanger                  lipgloss.TerminalColor
	Success, OnSuccess                lipgloss.TerminalColor
	Warning, OnWarning                lipgloss.TerminalColor
	Info, OnInfo                      lipgloss.TerminalColor
	Surface, SurfaceRaised, OnSurface lipgloss.TerminalColor
	SurfaceDanger, OnSurfaceDanger    lipgloss.TerminalColor
	SurfaceWarning, OnSurfaceWarning  lipgloss.TerminalColor
	Muted, Subtle                     lipgloss.TerminalColor
	Border, BorderActive              lipgloss.TerminalColor
	// Gradient ends for the progress bar, as hex.
	ProgressStart, ProgressEnd string
}

var tokens = map[string]pair{
	"Primary":          {"#0369A1", "#38BDF8"},
	"OnPrimary":        {"#FFFFFF", "#082F49"},
	"Accent":           {"#C2410C", "#FB923C"},
	"OnAccent":         {"#FFFFFF", "#1C1917"},
	"Danger":           {"#B91C1C", "#F87171"},
	"OnDanger":         {"#FFFFFF", "#18181B"},
	"Success":          {"#047857", "#34D399"},
	"OnSuccess":        {"#FFFFFF", "#022C22"},
	"Warning":          {"#92400E", "#FACC15"},
	"OnWarning":        {"#FFFFFF", "#1C1917"},
	"Info":             {"#1D4ED8", "#60A5FA"},
	"OnInfo":           {"#FFFFFF", "#0B1220"},
	"Surface":          {"#F4F4F5", "#181B22"},
	"SurfaceRaised":    {"#E4E4E7", "#232834"},
	"SurfaceDanger":    {"#FEE2E2", "#3B1518"},
	"OnSurfaceDanger":  {"#991B1B", "#FECACA"},
	"SurfaceWarning":   {"#FEF3C7", "#33260F"},
	"OnSurfaceWarning": {"#92400E", "#FDE68A"},
	"OnSurface":        {"#18181B", "#E4E7EC"},
	"Muted":            {"#52525B", "#9CA3AF"},
	"Subtle":           {"#71717A", "#6B7280"},
	"Border":           {"#D4D4D8", "#2E3545"},
	"BorderActive":     {"#0369A1", "#38BDF8"},
}

func newPalette(scheme Scheme, noColor bool) Palette {
	c := func(name string) lipgloss.TerminalColor {
		if noColor {
			return lipgloss.NoColor{}
		}
		p := tokens[name]
		switch scheme {
		case SchemeLight:
			return lipgloss.Color(p.light)
		case SchemeDark:
			return lipgloss.Color(p.dark)
		default:
			return lipgloss.AdaptiveColor{Light: p.light, Dark: p.dark}
		}
	}
	p := Palette{
		Primary: c("Primary"), OnPrimary: c("OnPrimary"),
		Accent: c("Accent"), OnAccent: c("OnAccent"),
		Danger: c("Danger"), OnDanger: c("OnDanger"),
		Success: c("Success"), OnSuccess: c("OnSuccess"),
		Warning: c("Warning"), OnWarning: c("OnWarning"),
		Info: c("Info"), OnInfo: c("OnInfo"),
		Surface: c("Surface"), SurfaceRaised: c("SurfaceRaised"), OnSurface: c("OnSurface"),
		SurfaceDanger: c("SurfaceDanger"), OnSurfaceDanger: c("OnSurfaceDanger"),
		SurfaceWarning: c("SurfaceWarning"), OnSurfaceWarning: c("OnSurfaceWarning"),
		Muted: c("Muted"), Subtle: c("Subtle"),
		Border: c("Border"), BorderActive: c("BorderActive"),
	}
	dark := scheme == SchemeDark || (scheme == SchemeAuto && !noColor && lipgloss.HasDarkBackground())
	if dark {
		p.ProgressStart, p.ProgressEnd = tokens["Primary"].dark, tokens["Accent"].dark
	} else {
		p.ProgressStart, p.ProgressEnd = tokens["Primary"].light, tokens["Accent"].light
	}
	return p
}

// schemeFromEnv reads HOIST_COLOR_SCHEME; invalid values mean auto.
func schemeFromEnv() Scheme {
	switch strings.ToLower(os.Getenv("HOIST_COLOR_SCHEME")) {
	case "light":
		return SchemeLight
	case "dark":
		return SchemeDark
	default:
		return SchemeAuto
	}
}

// NoColorEnv reports whether NO_COLOR is present, even when empty (no-color.org).
func NoColorEnv() bool {
	_, ok := os.LookupEnv("NO_COLOR")
	return ok
}
