package theme

import (
	"github.com/charmbracelet/bubbles/spinner"
	"github.com/charmbracelet/bubbles/textinput"
	"github.com/charmbracelet/lipgloss"
)

// ApplyTextInput styles a text input.
func ApplyTextInput(t Theme, ti *textinput.Model) {
	ti.Prompt = t.Glyphs.Cursor + " "
	ti.PromptStyle = t.Styles.Cursor
	ti.TextStyle = lipgloss.NewStyle()
	ti.PlaceholderStyle = t.Styles.Subtle
	ti.Cursor.Style = t.Styles.Cursor
}

// ApplyPassword styles a masked password input.
func ApplyPassword(t Theme, ti *textinput.Model) {
	ApplyTextInput(t, ti)
	ti.EchoMode = textinput.EchoPassword
	ti.EchoCharacter = []rune(t.Glyphs.PasswordMask)[0]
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
