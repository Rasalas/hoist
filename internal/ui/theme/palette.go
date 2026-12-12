// Package theme holds every color, glyph and Lip Gloss style hoist uses.
// Screens must not hardcode colors or ANSI codes; see DESIGN.md §2.
package theme

import (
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
	Primary, OnPrimary lipgloss.TerminalColor // brand: hoist pill, plan bar, focused button, folders
	Accent, OnAccent   lipgloss.TerminalColor // STAGING/DEV badge and target bar
	Danger, OnDanger   lipgloss.TerminalColor // LIVE badge and bar, errors, removed lines, deletes
	Success            lipgloss.TerminalColor // added lines, done
	Warning            lipgloss.TerminalColor // modified files, warnings
	Info               lipgloss.TerminalColor // renames
	Text               lipgloss.TerminalColor // file names, titles
	Muted, Subtle      lipgloss.TerminalColor // metadata; hints and disabled rows
	Raised, OnRaised   lipgloss.TerminalColor // unfocused buttons
	RowBg              lipgloss.TerminalColor // background of the row under the cursor
	AddBg, DelBg       lipgloss.TerminalColor // backgrounds of diff lines
}

var tokens = map[string]pair{
	"Primary":   {"#0369A1", "#38BDF8"},
	"OnPrimary": {"#FFFFFF", "#082F49"},
	"Accent":    {"#C2410C", "#FB923C"},
	"OnAccent":  {"#FFFFFF", "#1C1917"},
	"Danger":    {"#B91C1C", "#F87171"},
	"OnDanger":  {"#FFFFFF", "#1F0A0A"},
	"Success":   {"#047857", "#34D399"},
	"Warning":   {"#B45309", "#FBBF24"},
	"Info":      {"#1D4ED8", "#60A5FA"},
	"Text":      {"#18181B", "#E6E9EF"},
	"Muted":     {"#52525B", "#8B93A7"},
	"Subtle":    {"#8A8A93", "#5B6273"},
	"Raised":    {"#E4E4E7", "#2A2F3A"},
	"OnRaised":  {"#18181B", "#E6E9EF"},
	"RowBg":     {"#E9EEF4", "#141A24"},
	"AddBg":     {"#DCFCE7", "#0F2A1E"},
	"DelBg":     {"#FEE2E2", "#2E1215"},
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
	return Palette{
		Primary: c("Primary"), OnPrimary: c("OnPrimary"),
		Accent: c("Accent"), OnAccent: c("OnAccent"),
		Danger: c("Danger"), OnDanger: c("OnDanger"),
		Success: c("Success"), Warning: c("Warning"), Info: c("Info"),
		Text: c("Text"), Muted: c("Muted"), Subtle: c("Subtle"),
		Raised: c("Raised"), OnRaised: c("OnRaised"),
		RowBg: c("RowBg"), AddBg: c("AddBg"), DelBg: c("DelBg"),
	}
}

// schemeFromEnv reads HOIST_COLOR_SCHEME; invalid values mean auto.
func schemeFromEnv(env func(string) (string, bool)) Scheme {
	v, _ := env("HOIST_COLOR_SCHEME")
	switch strings.ToLower(v) {
	case "light":
		return SchemeLight
	case "dark":
		return SchemeDark
	default:
		return SchemeAuto
	}
}

// noColorEnv reports whether NO_COLOR is present, even when empty (no-color.org).
func noColorEnv(env func(string) (string, bool)) bool {
	_, ok := env("NO_COLOR")
	return ok
}
