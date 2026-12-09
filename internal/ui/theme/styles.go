package theme

import (
	"github.com/charmbracelet/lipgloss"
	"github.com/muesli/termenv"
)

// Styles is the inventory from DESIGN.md §5.3.
type Styles struct {
	AppBar, AppTitle, AppMeta                                       lipgloss.Style
	TargetBannerLive, TargetBannerStaging, TargetHost, TargetMeta   lipgloss.Style
	BadgeLive, BadgeStaging, BadgePlaintext                         lipgloss.Style
	BadgeSuccess, BadgeError                                        lipgloss.Style
	NoticeWarning, NoticeInfo, NoticeDanger, CardSuccess, CardError lipgloss.Style
	SectionHeader, Divider                                          lipgloss.Style
	RowNormal, RowSelected, RowDisabled                             lipgloss.Style
	PathDir, PathBase                                               lipgloss.Style
	DiffAdd, DiffModify, DiffDelete, DiffRename                     lipgloss.Style
	FileSize                                                        lipgloss.Style
	PaneHeader, PaneHeaderFocused, PaneDivider, LineNumber          lipgloss.Style
	Modal, ModalDanger                                              lipgloss.Style
	ButtonPrimary, ButtonDanger, ButtonNeutral, ButtonDisabled      lipgloss.Style
	Footer, FooterKey, FooterDesc, Spinner                          lipgloss.Style
	// Plain-text accents for line output.
	TextSuccess, TextDanger, TextWarning, TextInfo, TextMuted, TextPrimary lipgloss.Style
}

// Theme bundles palette, glyphs and styles.
type Theme struct {
	Palette Palette
	Glyphs  Glyphs
	Styles  Styles
	NoColor bool
	ASCII   bool
	Plain   bool // no escape codes at all
}

// Options override environment detection.
type Options struct {
	Plain bool // --plain or non-TTY output: no ANSI at all, ASCII glyphs
}

// Default builds a theme from NO_COLOR, HOIST_COLOR_SCHEME and HOIST_ASCII.
func Default() Theme { return New(Options{}) }

// New builds a theme. Plain mode also switches the global Lip Gloss renderer
// to the ASCII profile so no style emits escape codes.
func New(o Options) Theme {
	t := Theme{NoColor: NoColorEnv() || o.Plain, ASCII: asciiEnv() || o.Plain, Plain: o.Plain}
	if o.Plain {
		lipgloss.SetColorProfile(termenv.Ascii)
	}
	t.Palette = newPalette(schemeFromEnv(), t.NoColor)
	t.Glyphs = unicodeGlyphs
	if t.ASCII {
		t.Glyphs = asciiGlyphs
	}
	t.Styles = newStyles(t.Palette, t.NoColor)
	return t
}

func newStyles(p Palette, noColor bool) Styles {
	s := lipgloss.NewStyle
	leftBar := func(c lipgloss.TerminalColor) lipgloss.Style {
		return s().Border(lipgloss.ThickBorder(), false, false, false, true).BorderForeground(c).Padding(0, 1)
	}
	fill := func(bg, fg lipgloss.TerminalColor) lipgloss.Style {
		if noColor {
			return s().Reverse(true).Bold(true).Padding(0, 1)
		}
		return s().Background(bg).Foreground(fg).Bold(true).Padding(0, 1)
	}
	fg := func(c lipgloss.TerminalColor, bold bool) lipgloss.Style {
		if noColor {
			return s().Bold(bold)
		}
		return s().Foreground(c).Bold(bold)
	}
	faint := func(c lipgloss.TerminalColor) lipgloss.Style {
		if noColor {
			return s().Faint(true)
		}
		return s().Foreground(c)
	}

	st := Styles{
		AppBar:     s().Padding(0, 1),
		AppTitle:   fg(p.Primary, true),
		AppMeta:    faint(p.Muted),
		TargetHost: s().Bold(true),
		TargetMeta: faint(p.Muted),

		BadgeLive:      fill(p.Danger, p.OnDanger),
		BadgeStaging:   fill(p.Accent, p.OnAccent),
		BadgePlaintext: fill(p.Warning, p.OnWarning),
		BadgeSuccess:   fill(p.Success, p.OnSuccess),
		BadgeError:     fill(p.Danger, p.OnDanger),

		TargetBannerLive:    leftBar(p.Danger).Background(p.SurfaceDanger).Foreground(p.OnSurfaceDanger),
		TargetBannerStaging: leftBar(p.Accent).Background(p.Surface).Foreground(p.OnSurface),
		NoticeWarning:       leftBar(p.Warning).Background(p.SurfaceWarning).Foreground(p.OnSurfaceWarning),
		NoticeInfo:          leftBar(p.Info),
		NoticeDanger:        leftBar(p.Danger),
		CardSuccess:         leftBar(p.Success),
		CardError:           leftBar(p.Danger).Background(p.SurfaceDanger).Foreground(p.OnSurfaceDanger),

		SectionHeader: fg(p.Muted, true),
		Divider:       faint(p.Border),

		RowNormal:   s(),
		RowSelected: s().Background(p.SurfaceRaised).Foreground(p.OnSurface).Bold(true),
		RowDisabled: faint(p.Subtle).Faint(true),

		PathDir:  faint(p.Muted).Faint(true),
		PathBase: s(),

		DiffAdd:    fg(p.Success, true),
		DiffModify: fg(p.Warning, true),
		DiffDelete: fg(p.Danger, true),
		DiffRename: fg(p.Info, true),

		FileSize:          faint(p.Muted).Width(9).Align(lipgloss.Right),
		PaneHeader:        fg(p.Muted, true),
		PaneHeaderFocused: fg(p.Primary, true),
		PaneDivider:       faint(p.Border),
		LineNumber:        faint(p.Subtle).Width(4).Align(lipgloss.Right),

		Modal:       s().Border(lipgloss.RoundedBorder()).BorderForeground(p.BorderActive).Padding(1, 2),
		ModalDanger: s().Border(lipgloss.RoundedBorder()).BorderForeground(p.Danger).Padding(1, 2),

		ButtonPrimary:  fill(p.Accent, p.OnAccent).Padding(0, 2),
		ButtonDanger:   fill(p.Danger, p.OnDanger).Padding(0, 2),
		ButtonNeutral:  s().Background(p.SurfaceRaised).Foreground(p.OnSurface).Padding(0, 2),
		ButtonDisabled: faint(p.Subtle).Faint(true).Padding(0, 2),

		Footer:     s().Padding(0, 1),
		FooterKey:  s().Bold(true),
		FooterDesc: faint(p.Muted),
		Spinner:    fg(p.Primary, false),

		TextSuccess: fg(p.Success, false),
		TextDanger:  fg(p.Danger, false),
		TextWarning: fg(p.Warning, false),
		TextInfo:    fg(p.Info, false),
		TextMuted:   faint(p.Muted),
		TextPrimary: fg(p.Primary, false),
	}
	if noColor {
		st.RowSelected = s().Reverse(true).Bold(true)
		st.PaneHeaderFocused = s().Bold(true).Underline(true)
		st.ButtonNeutral = s().Padding(0, 2)
	}
	return st
}
