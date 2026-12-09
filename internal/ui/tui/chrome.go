// Package tui holds hoist's Bubble Tea screens: push review/progress/summary
// and the remote browser. Layout follows DESIGN.md §3.
package tui

import (
	"fmt"
	"strings"

	"github.com/charmbracelet/bubbles/help"
	"github.com/charmbracelet/bubbles/key"
	"github.com/charmbracelet/lipgloss"
	"github.com/rasalas/hoist/internal/ui/format"
	"github.com/rasalas/hoist/internal/ui/theme"
)

// Minimum terminal size before the "too small" guard takes over.
const (
	minWidth  = 60
	minHeight = 18
	wideWidth = 96
)

// TargetInfo is what the Target Banner shows. It never scrolls away.
type TargetInfo struct {
	Live       bool
	EnvLabel   string // LIVE, STAGING, DEV
	URL        string // proto://user@host:port/root, no credentials
	Host       string
	RemoteRoot string
	Name       string // target name
	Source     string // config file
	Auth       string // configured or resolved credential source
	Security   string // transport once connected
	Plaintext  bool
	Extra      string // e.g. "base: origin/main (a8f31c2)"
}

type chrome struct {
	th     theme.Theme
	width  int
	height int
}

func (c chrome) tooSmall() bool { return c.width < minWidth || c.height < minHeight }

func (c chrome) tooSmallView() string {
	msg := fmt.Sprintf("Terminal too small (%dx%d). Resize to at least %dx%d or run with --plain.", c.width, c.height, minWidth, minHeight)
	return lipgloss.Place(c.width, c.height, lipgloss.Center, lipgloss.Center, lipgloss.NewStyle().Width(max(10, c.width-4)).Render(msg))
}

func (c chrome) rule() string {
	return c.th.Styles.Divider.Render(strings.Repeat(c.th.Glyphs.Rule, max(0, c.width)))
}

// appBar renders " hoist  push · uploading            meta ".
func (c chrome) appBar(screen, meta string) string {
	st := c.th.Styles
	left := " " + st.AppTitle.Render("hoist") + "  " + screen
	right := st.AppMeta.Render(meta) + " "
	gap := c.width - lipgloss.Width(left) - lipgloss.Width(right)
	if gap < 1 {
		right = ""
		gap = max(0, c.width-lipgloss.Width(left))
	}
	return left + strings.Repeat(" ", gap) + right
}

// banner renders the two-line Target Banner with a semantic left bar.
func (c chrome) banner(t TargetInfo, second string) string {
	st := c.th.Styles
	style, badge := st.TargetBannerStaging, st.BadgeStaging
	if t.Live {
		style, badge = st.TargetBannerLive, st.BadgeLive
	}
	label := t.EnvLabel
	if c.th.NoColor {
		label = "[" + label + "]"
	}
	b := badge.Render(label)
	inner := c.width - 3 // bar + padding
	url := t.URL
	plain := ""
	if t.Plaintext {
		plain = " " + st.BadgePlaintext.Render(c.th.Glyphs.Warn+" FTP PLAINTEXT")
	}
	room := inner - lipgloss.Width(b) - 2 - lipgloss.Width(plain)
	if lipgloss.Width(url) > room {
		// Keep the host intact; shorten the remote path in the middle.
		head := strings.TrimSuffix(url, t.RemoteRoot)
		url = head + format.MiddleTruncate(t.RemoteRoot, max(8, room-lipgloss.Width(head)), c.th.Glyphs.Ellipsis)
	}
	line1 := b + "  " + url + plain
	pad := strings.Repeat(" ", lipgloss.Width(b)+2)
	line2 := pad + st.TargetMeta.Render(truncate(second, inner-len(pad)))
	return style.Width(c.width).Render(line1 + "\n" + line2)
}

// bannerMeta builds the second banner line.
func bannerMeta(t TargetInfo, wide bool) string {
	sep := "   "
	if !wide {
		sep = " · "
	}
	parts := []string{fmt.Sprintf("target: %s (%s)", t.Name, t.Source), "auth: " + t.Auth}
	if t.Security != "" {
		parts = append(parts, t.Security)
	}
	if t.Extra != "" {
		parts = append(parts, t.Extra)
	}
	return strings.Join(parts, sep)
}

// footer renders the key help on the left and a status on the right.
func (c chrome) footer(h help.Model, keys []key.Binding, status string) string {
	right := c.th.Styles.FooterDesc.Render(status)
	h.Width = max(10, c.width-lipgloss.Width(right)-3)
	left := " " + h.ShortHelpView(keys)
	gap := c.width - lipgloss.Width(left) - lipgloss.Width(right) - 1
	return left + strings.Repeat(" ", max(1, gap)) + right
}

// notice renders a left-bar strip.
func (c chrome) notice(style lipgloss.Style, text string) string {
	return style.Width(c.width).Render(truncate(text, c.width-4))
}

// overlay centers a modal in the body area.
func (c chrome) overlay(modal string, height int) string {
	return lipgloss.Place(c.width, height, lipgloss.Center, lipgloss.Center, modal)
}

// fit pads or cuts s to exactly n lines.
func fit(s string, n int) string {
	if n <= 0 {
		return ""
	}
	lines := strings.Split(s, "\n")
	if len(lines) > n {
		lines = lines[:n]
	}
	for len(lines) < n {
		lines = append(lines, "")
	}
	return strings.Join(lines, "\n")
}

func truncate(s string, w int) string {
	if w <= 0 {
		return ""
	}
	if lipgloss.Width(s) <= w {
		return s
	}
	r := []rune(s)
	if len(r) > w {
		r = r[:max(0, w-1)]
	}
	return string(r) + "…"
}

// pathCell renders a path with a dimmed directory and a crisp base name.
func pathCell(th theme.Theme, p string, width int, selected bool) string {
	p = format.LeftTruncate(p, width, th.Glyphs.Ellipsis)
	dir, base := "", p
	if i := strings.LastIndex(p, "/"); i >= 0 {
		dir, base = p[:i+1], p[i+1:]
	}
	bs := th.Styles.PathBase
	if selected {
		bs = bs.Bold(true)
	}
	cell := th.Styles.PathDir.Render(dir) + bs.Render(base)
	return cell + strings.Repeat(" ", max(0, width-lipgloss.Width(dir+base)))
}
