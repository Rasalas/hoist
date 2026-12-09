package theme

import (
	"github.com/charmbracelet/bubbles/help"
	"github.com/charmbracelet/bubbles/progress"
	"github.com/charmbracelet/bubbles/spinner"
	"github.com/charmbracelet/bubbles/textinput"
	"github.com/charmbracelet/lipgloss"
	"github.com/muesli/termenv"
)

// ApplyTextInput styles a text input.
func ApplyTextInput(t Theme, ti *textinput.Model) {
	ti.Prompt = "> "
	ti.PromptStyle = t.Styles.TextPrimary
	ti.TextStyle = lipgloss.NewStyle()
	ti.PlaceholderStyle = lipgloss.NewStyle().Faint(true)
	ti.Cursor.Style = t.Styles.TextPrimary
}

// ApplyPassword styles a masked password input.
func ApplyPassword(t Theme, ti *textinput.Model) {
	ApplyTextInput(t, ti)
	ti.EchoMode = textinput.EchoPassword
	ti.EchoCharacter = []rune(t.Glyphs.PasswordMask)[0]
}

// NewProgress returns the overall upload progress bar.
func NewProgress(t Theme, width int) progress.Model {
	opts := []progress.Option{
		progress.WithWidth(width),
		progress.WithoutPercentage(),
		progress.WithFillCharacters(t.Glyphs.ProgressFull, t.Glyphs.ProgressNone),
	}
	if t.NoColor {
		opts = append(opts, progress.WithSolidFill(""), progress.WithColorProfile(termenv.Ascii))
	} else {
		opts = append(opts, progress.WithGradient(t.Palette.ProgressStart, t.Palette.ProgressEnd))
	}
	p := progress.New(opts...)
	p.EmptyColor = ""
	return p
}

// NewSpinner returns the activity spinner.
func NewSpinner(t Theme) spinner.Model {
	s := spinner.New()
	s.Spinner = spinner.MiniDot
	if t.ASCII {
		s.Spinner = spinner.Line
	}
	s.Style = t.Styles.Spinner
	return s
}

// NewHelp returns the footer key help.
func NewHelp(t Theme) help.Model {
	h := help.New()
	sep := " " + t.Glyphs.Sep + " "
	h.ShortSeparator = sep
	h.FullSeparator = "   "
	h.Ellipsis = t.Glyphs.Ellipsis
	h.Styles.ShortKey = t.Styles.FooterKey
	h.Styles.ShortDesc = t.Styles.FooterDesc
	h.Styles.ShortSeparator = t.Styles.FooterDesc
	h.Styles.FullKey = t.Styles.FooterKey
	h.Styles.FullDesc = t.Styles.FooterDesc
	h.Styles.FullSeparator = t.Styles.FooterDesc
	h.Styles.Ellipsis = t.Styles.FooterDesc
	return h
}
