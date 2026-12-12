// Package view renders hoist's inline output: the header, cards with a left
// bar, the diff-like plan, diffs and the action row. Everything returns
// strings no wider than the given width (0 means unlimited), so the same
// pieces serve printed output and the live part of the TUI. See DESIGN.md §3.
package view

import (
	"strings"

	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
	"github.com/rasalas/hoist/internal/ui/theme"
)

// Tone colors a Part.
type Tone int

const (
	ToneMuted Tone = iota
	ToneText
	ToneOK
	ToneWarn
	ToneBad
)

// Part is a piece of a status line with an optional leading glyph.
type Part struct {
	Glyph string
	Text  string
	Tone  Tone
}

// Muted, OK, Warn and Bad build parts with the theme's glyphs.
func Muted(s string) Part                { return Part{Text: s} }
func Text(s string) Part                 { return Part{Text: s, Tone: ToneText} }
func OK(th theme.Theme, s string) Part   { return Part{Glyph: th.Glyphs.OK, Text: s, Tone: ToneOK} }
func Warn(th theme.Theme, s string) Part { return Part{Glyph: th.Glyphs.Warn, Text: s, Tone: ToneWarn} }
func Bad(th theme.Theme, s string) Part  { return Part{Glyph: th.Glyphs.Fail, Text: s, Tone: ToneBad} }
func Note(th theme.Theme, s string) Part { return Part{Glyph: th.Glyphs.Info, Text: s} }

func (p Part) plainWidth() int {
	w := lipgloss.Width(p.Text)
	if p.Glyph != "" {
		w += lipgloss.Width(p.Glyph) + 1
	}
	return w
}

func (p Part) render(th theme.Theme, text string) string {
	st := th.Styles
	glyph, body := st.Muted, st.Muted
	switch p.Tone {
	case ToneText:
		glyph, body = st.Text, st.Text
	case ToneOK:
		glyph = st.OK
	case ToneWarn:
		glyph, body = st.Warn, st.Warn
	case ToneBad:
		glyph, body = st.Fail, st.Fail
	}
	out := body.Render(text)
	if p.Glyph != "" {
		out = glyph.Render(p.Glyph) + " " + out
	}
	return out
}

// Parts joins parts with a separator and wraps at part boundaries.
func Parts(th theme.Theme, parts []Part, width int) []string {
	sep := " " + th.Glyphs.Sep + " "
	var lines []string
	cur, curW := "", 0
	for _, p := range parts {
		if p.Text == "" && p.Glyph == "" {
			continue
		}
		pw := p.plainWidth()
		switch {
		case cur == "":
		case width > 0 && curW+len(sep)+pw > width:
			lines = append(lines, cur)
			cur, curW = "", 0
		default:
			cur += th.Styles.Subtle.Render(sep)
			curW += lipgloss.Width(sep)
		}
		if width > 0 && curW+pw > width {
			// A single part longer than the line: wrap its words.
			for i, l := range wrap(p.Text, max(8, width-glyphW(p))) {
				q := p
				if i > 0 {
					q.Glyph = ""
					l = strings.Repeat(" ", glyphW(p)) + l
				}
				if i > 0 || cur != "" {
					lines = append(lines, cur)
				}
				cur = q.render(th, l)
				curW = lipgloss.Width(cur)
			}
			continue
		}
		cur += p.render(th, p.Text)
		curW += pw
	}
	if cur != "" {
		lines = append(lines, cur)
	}
	return lines
}

func glyphW(p Part) int {
	if p.Glyph == "" {
		return 0
	}
	return lipgloss.Width(p.Glyph) + 1
}

// wrap breaks plain text into lines of at most w cells at spaces.
func wrap(s string, w int) []string {
	if w <= 0 || lipgloss.Width(s) <= w {
		return []string{s}
	}
	var out []string
	line := ""
	for _, word := range strings.Fields(s) {
		switch {
		case line == "":
			line = word
		case lipgloss.Width(line)+1+lipgloss.Width(word) <= w:
			line += " " + word
		default:
			out = append(out, line)
			line = word
		}
		for lipgloss.Width(line) > w {
			r := []rune(line)
			out = append(out, string(r[:w]))
			line = string(r[w:])
		}
	}
	if line != "" {
		out = append(out, line)
	}
	return out
}

// Fit cuts a styled line to width cells with an ellipsis.
func Fit(th theme.Theme, s string, width int) string {
	if width <= 0 || lipgloss.Width(s) <= width {
		return s
	}
	return ansi.Truncate(s, width, th.Glyphs.Ellipsis)
}

// Pad right-pads a styled string to w cells.
func Pad(s string, w int) string {
	if d := w - lipgloss.Width(s); d > 0 {
		return s + strings.Repeat(" ", d)
	}
	return s
}

// LPad left-pads a styled string to w cells.
func LPad(s string, w int) string {
	if d := w - lipgloss.Width(s); d > 0 {
		return strings.Repeat(" ", d) + s
	}
	return s
}

// Header is the first line of every command: the hoist pill, the command and context.
func Header(th theme.Theme, command, meta string, width int) string {
	st := th.Styles
	brand := st.Brand.Render("hoist")
	if th.Plain {
		brand = "hoist"
	}
	line := brand + " " + st.Command.Render(command)
	if meta != "" {
		room := width - lipgloss.Width(line) - 3
		if width <= 0 || room > 8 {
			line += "   " + Fit(th, st.Muted.Render(meta), room)
		}
	}
	return line
}

// Badge renders an environment label (LIVE red, others accent).
func Badge(th theme.Theme, label string, live bool) string {
	if th.Plain {
		return "[" + label + "]"
	}
	if live {
		return th.Styles.BadgeLive.Render(label)
	}
	return th.Styles.BadgeStaging.Render(label)
}

// Bar is the left bar of a card.
func Bar(style lipgloss.Style) string { return style.UnsetPaddingLeft().Render("") }

// Card renders lines behind a left bar in the style's color. Lines are not
// padded, so plain output carries no trailing spaces.
func Card(style lipgloss.Style, lines []string) string {
	if len(lines) == 0 {
		return ""
	}
	bar := Bar(style)
	out := make([]string, len(lines))
	for i, l := range lines {
		if l == "" {
			out[i] = bar
			continue
		}
		out[i] = bar + " " + l
	}
	return strings.Join(out, "\n")
}

// inner is the content width of a card.
func inner(width int) int {
	if width <= 0 {
		return 0
	}
	return max(10, width-2)
}

// Target describes the target card.
type Target struct {
	Live   bool
	Env    string // LIVE, STAGING, DEV
	Name   string
	URL    string
	Source string // config file
	Status []Part // second line: login, transport, deploy marker
	Notes  []Part // warnings, one per line
}

// TargetCard shows where a command goes: badge, name, URL, then status.
func TargetCard(th theme.Theme, t Target, width int) string {
	st := th.Styles
	w := inner(width)
	head := Badge(th, t.Env, t.Live) + "  " + st.Title.Render(t.Name)
	url := t.URL
	room := w - lipgloss.Width(head) - 2
	src := ""
	if t.Source != "" {
		src = "  " + th.Glyphs.Sep + "  " + t.Source
	}
	switch {
	case w == 0 || lipgloss.Width(url+src) <= room:
		url += src
	case lipgloss.Width(url) > room:
		url = middle(url, room, th.Glyphs.Ellipsis)
	}
	lines := []string{head + "  " + st.Muted.Render(url)}
	lines = append(lines, Parts(th, t.Status, w)...)
	for _, n := range t.Notes {
		lines = append(lines, Parts(th, []Part{n}, w)...)
	}
	style := st.CardStaging
	if t.Live {
		style = st.CardLive
	}
	return Card(style, lines)
}

// middle shortens s in the middle, keeping the scheme and host readable.
func middle(s string, w int, ell string) string {
	r := []rune(s)
	if w <= 0 || len(r) <= w {
		return s
	}
	if w <= len([]rune(ell))+2 {
		return string(r[:max(0, w)])
	}
	keep := w - len([]rune(ell))
	left := keep * 2 / 3
	return string(r[:left]) + ell + string(r[len(r)-(keep-left):])
}

// Lines renders parts one per line, wrapped (notices below a card).
func Lines(th theme.Theme, parts []Part, width int) []string {
	var out []string
	for _, p := range parts {
		out = append(out, Parts(th, []Part{p}, width)...)
	}
	return out
}

// Message is a card with a title line and parts below it, for results and errors.
func Message(th theme.Theme, style lipgloss.Style, title string, parts []Part, width int) string {
	w := inner(width)
	lines := []string{Fit(th, title, w)}
	lines = append(lines, Lines(th, parts, w)...)
	return Card(style, lines)
}
