package theme

import (
	"os"
	"strings"
)

// Glyphs are the symbols from DESIGN.md §2.5, each with an ASCII fallback.
type Glyphs struct {
	Cursor, Checked, Unchecked string
	OK, Fail, Warn, Queued     string
	Up, Down, Delete           string
	FolderOpen, FolderClosed   string
	Lock, PasswordMask         string
	Sep, Bar, Rule             string
	ProgressFull, ProgressNone rune
	VSplit, Ellipsis           string
}

var unicodeGlyphs = Glyphs{
	Cursor: "▸", Checked: "✓", Unchecked: "·",
	OK: "✓", Fail: "✗", Warn: "!", Queued: "○",
	Up: "↑", Down: "↓", Delete: "×",
	FolderOpen: "▾", FolderClosed: "▸",
	Lock: "⚿", PasswordMask: "•",
	Sep: "·", Bar: "┃", Rule: "─",
	ProgressFull: '█', ProgressNone: '░',
	VSplit: "│", Ellipsis: "…",
}

var asciiGlyphs = Glyphs{
	Cursor: ">", Checked: "x", Unchecked: " ",
	OK: "OK", Fail: "ERR", Warn: "!", Queued: ".",
	Up: "^", Down: "v", Delete: "-",
	FolderOpen: "v", FolderClosed: ">",
	Lock: "*", PasswordMask: "*",
	Sep: "|", Bar: "|", Rule: "-",
	ProgressFull: '#', ProgressNone: '-',
	VSplit: "|", Ellipsis: "...",
}

// asciiEnv reports whether HOIST_ASCII=1 or a C locale asks for ASCII output.
func asciiEnv() bool {
	if os.Getenv("HOIST_ASCII") == "1" {
		return true
	}
	for _, k := range []string{"LC_ALL", "LC_CTYPE", "LANG"} {
		if v := os.Getenv(k); v != "" {
			return v == "C" || v == "POSIX" || !strings.Contains(strings.ToUpper(v), "UTF")
		}
	}
	return false
}
