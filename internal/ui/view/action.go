package view

import (
	"strings"

	"github.com/charmbracelet/lipgloss"
	"github.com/rasalas/hoist/internal/ui/theme"
)

// Button is one choice of the action row.
type Button struct {
	Label string
	Off   bool // shown, but cannot be chosen
}

// Buttons renders the action row. The focused button carries the cursor and
// the brand fill; widths never change with focus.
func Buttons(th theme.Theme, bs []Button, focus int) string {
	st, g := th.Styles, th.Glyphs
	var parts []string
	for i, b := range bs {
		switch {
		case i == focus && !b.Off:
			parts = append(parts, st.ButtonFocus.Render(g.Cursor+" "+b.Label))
		case b.Off:
			parts = append(parts, st.ButtonOff.Render("  "+b.Label))
		default:
			parts = append(parts, st.ButtonIdle.Render("  "+b.Label))
		}
	}
	return strings.Join(parts, "  ")
}

// Question is the bold line above the buttons with muted context after it.
// The meta moves to a second line when both do not fit.
func Question(th theme.Theme, q, meta string, width int) []string {
	line := th.Styles.Title.Render(q)
	if meta == "" {
		return []string{Fit(th, line, width)}
	}
	m := th.Styles.Muted.Render(meta)
	if width <= 0 || lipgloss.Width(line)+2+lipgloss.Width(m) <= width {
		return []string{Fit(th, line+"  "+m, width)}
	}
	return []string{Fit(th, line, width), Fit(th, m, width)}
}

// Hint renders key help: pairs of key and description.
func Hint(th theme.Theme, width int, pairs ...string) string {
	st := th.Styles
	sep := st.Hint.Render(" " + th.Glyphs.Sep + " ")
	var parts []string
	w := 0
	for i := 0; i+1 < len(pairs); i += 2 {
		p := st.HintKey.Render(pairs[i]) + st.Hint.Render(" "+pairs[i+1])
		pw := lipgloss.Width(p)
		if width > 0 && w+pw+3 > width && len(parts) > 0 {
			break
		}
		parts = append(parts, p)
		w += pw + 3
	}
	return strings.Join(parts, sep)
}

// ProgressBar is a bar of width cells filled to pct (0..1).
func ProgressBar(th theme.Theme, pct float64, width int) string {
	pct = min(1, max(0, pct))
	full := int(pct*float64(width) + 0.5)
	g := th.Glyphs
	return th.Styles.Spinner.Render(strings.Repeat(string(g.ProgressFull), full)) +
		th.Styles.Subtle.Render(strings.Repeat(string(g.ProgressNone), width-full))
}
