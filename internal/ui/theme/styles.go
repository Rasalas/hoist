package theme

import (
	"io"
	"os"
	"strings"

	"github.com/charmbracelet/lipgloss"
	"github.com/muesli/termenv"
)

// Styles is the inventory from DESIGN.md §5.
type Styles struct {
	Brand, Command, Title, Text, Muted, Subtle lipgloss.Style

	BadgeLive, BadgeStaging lipgloss.Style
	// Cards carry their meaning in a left bar.
	CardLive, CardStaging, CardPlan, CardOK, CardFail, CardWarn lipgloss.Style

	PathDir, PathBase, Folder               lipgloss.Style
	SymAdd, SymMod, SymDel, SymRename       lipgloss.Style
	NumAdd, NumDel                          lipgloss.Style
	DiffAdd, DiffDel, DiffHunk, DiffContext lipgloss.Style

	ButtonFocus, ButtonIdle, ButtonOff lipgloss.Style
	Cursor, RowFocus, RowOff           lipgloss.Style
	Hint, HintKey                      lipgloss.Style

	OK, Fail, Warn, Info, Spinner lipgloss.Style
}

// Theme bundles palette, glyphs and styles.
type Theme struct {
	Palette Palette
	Glyphs  Glyphs
	Styles  Styles
	NoColor bool
	ASCII   bool
	Plain   bool // no escape codes at all
	// Renderer builds every style; its color profile belongs to this theme only.
	Renderer *lipgloss.Renderer
}

// Options override environment detection.
type Options struct {
	Plain bool // --plain or non-TTY output: no ANSI at all, ASCII glyphs
	// Scheme, NoColor and ASCII force a variant regardless of the environment (golden tests).
	Scheme  Scheme
	NoColor bool
	ASCII   bool
	Fixed   bool // ignore NO_COLOR, HOIST_COLOR_SCHEME and HOIST_ASCII
	// Output is where the styles are written; its terminal decides the color
	// profile unless Profile is set. Default: os.Stdout.
	Output  io.Writer
	Profile *termenv.Profile
	// LookupEnv reads the environment (default os.LookupEnv).
	LookupEnv func(string) (string, bool)
}

// Default builds a theme from NO_COLOR, HOIST_COLOR_SCHEME and HOIST_ASCII.
func Default() Theme { return New(Options{}) }

// New builds a theme with its own Lip Gloss renderer. Plain mode gives the
// renderer the ASCII profile so no style emits escape codes.
func New(o Options) Theme {
	t := Theme{NoColor: o.NoColor || o.Plain, ASCII: o.ASCII || o.Plain, Plain: o.Plain}
	env := o.LookupEnv
	if env == nil {
		env = os.LookupEnv
	}
	scheme := o.Scheme
	if !o.Fixed {
		t.NoColor = t.NoColor || noColorEnv(env)
		t.ASCII = t.ASCII || asciiEnv(env)
		if scheme == SchemeAuto {
			scheme = schemeFromEnv(env)
		}
	}
	out := o.Output
	if out == nil {
		out = os.Stdout
	}
	t.Renderer = lipgloss.NewRenderer(out)
	switch {
	case o.Plain:
		t.Renderer.SetColorProfile(termenv.Ascii)
	case o.Profile != nil:
		t.Renderer.SetColorProfile(*o.Profile)
	}
	t.Palette = newPalette(scheme, t.NoColor)
	t.Glyphs = unicodeGlyphs
	if t.ASCII {
		t.Glyphs = asciiGlyphs
	}
	t.Styles = newStyles(t.Renderer, t.Palette, t.Glyphs, t.NoColor)
	return t
}

// NewStyle starts a style on the theme's renderer.
func (t Theme) NewStyle() lipgloss.Style {
	if t.Renderer == nil {
		return lipgloss.NewStyle()
	}
	return t.Renderer.NewStyle()
}

func newStyles(r *lipgloss.Renderer, p Palette, g Glyphs, noColor bool) Styles {
	s := r.NewStyle
	bar := lipgloss.Border{Left: g.Bar}
	card := func(c lipgloss.TerminalColor) lipgloss.Style {
		return s().Border(bar, false, false, false, true).BorderForeground(c).PaddingLeft(1)
	}
	fill := func(bg, fg lipgloss.TerminalColor) lipgloss.Style {
		if noColor {
			return s().Reverse(true).Bold(true).Padding(0, 1)
		}
		return s().Background(bg).Foreground(fg).Bold(true).Padding(0, 1)
	}
	fg := func(c lipgloss.TerminalColor) lipgloss.Style {
		if noColor {
			return s()
		}
		return s().Foreground(c)
	}
	faint := func(c lipgloss.TerminalColor) lipgloss.Style {
		if noColor {
			return s().Faint(true)
		}
		return s().Foreground(c)
	}

	st := Styles{
		Brand:   fill(p.Primary, p.OnPrimary),
		Command: fg(p.Text).Bold(true),
		Title:   fg(p.Text).Bold(true),
		Text:    fg(p.Text),
		Muted:   faint(p.Muted),
		Subtle:  faint(p.Subtle),

		BadgeLive:    fill(p.Danger, p.OnDanger),
		BadgeStaging: fill(p.Accent, p.OnAccent),

		CardLive:    card(p.Danger),
		CardStaging: card(p.Accent),
		CardPlan:    card(p.Primary),
		CardOK:      card(p.Success),
		CardFail:    card(p.Danger),
		CardWarn:    card(p.Warning),

		PathDir:   faint(p.Muted),
		PathBase:  fg(p.Text),
		Folder:    fg(p.Primary),
		SymAdd:    fg(p.Success).Bold(true),
		SymMod:    fg(p.Warning).Bold(true),
		SymDel:    fg(p.Danger).Bold(true),
		SymRename: fg(p.Info).Bold(true),
		NumAdd:    fg(p.Success),
		NumDel:    fg(p.Danger),

		DiffAdd:     fg(p.Success).Background(p.AddBg),
		DiffDel:     fg(p.Danger).Background(p.DelBg),
		DiffHunk:    fg(p.Primary),
		DiffContext: faint(p.Muted),

		ButtonFocus: fill(p.Primary, p.OnPrimary),
		ButtonIdle:  s().Background(p.Raised).Foreground(p.OnRaised).Padding(0, 1),
		ButtonOff:   faint(p.Subtle).Padding(0, 1),
		Cursor:      fg(p.Primary).Bold(true),
		RowFocus:    s().Background(p.RowBg),
		RowOff:      faint(p.Subtle),
		Hint:        faint(p.Muted).Italic(true),
		HintKey:     faint(p.Muted).Bold(true),

		OK:      fg(p.Success),
		Fail:    fg(p.Danger),
		Warn:    fg(p.Warning),
		Info:    faint(p.Muted),
		Spinner: fg(p.Primary),
	}
	if noColor {
		st.ButtonIdle = s().Padding(0, 1)
		st.ButtonOff = s().Faint(true).Padding(0, 1)
		st.DiffAdd, st.DiffDel, st.RowFocus = s(), s(), s()
		st.Folder = s().Underline(true)
	}
	return st
}

// Highlight puts the background of the focused row behind a styled line, w
// cells wide. Terminals with 16 colors or fewer have no shade faint enough.
func (t Theme) Highlight(s string, w int) string {
	if t.NoColor || t.Renderer == nil || t.Renderer.ColorProfile() > termenv.ANSI256 {
		return s
	}
	on, off, ok := strings.Cut(t.Styles.RowFocus.Render("x"), "x")
	if !ok || on == "" {
		return s
	}
	if d := w - lipgloss.Width(s); d > 0 {
		s += strings.Repeat(" ", d)
	}
	return on + strings.ReplaceAll(s, off, off+on) + off
}
