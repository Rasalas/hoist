package theme

import (
	"strings"
)

// Glyphs are the symbols from DESIGN.md §2.4, each with an ASCII fallback.
type Glyphs struct {
	Cursor, Checked, Unchecked, Partial string
	OK, Fail, Warn, Info, Queued        string
	Added, Modified, Removed, Renamed   string
	Up, Down                            string
	FolderOpen, FolderClosed            string
	Lock, PasswordMask                  string
	Sep, Bar, Rule, Ellipsis            string
	ProgressFull, ProgressNone          rune
}

var unicodeGlyphs = Glyphs{
	Cursor: "›", Checked: "✓", Unchecked: "·", Partial: "◦",
	OK: "✓", Fail: "✗", Warn: "!", Info: "·", Queued: "○",
	Added: "+", Modified: "~", Removed: "−", Renamed: "→",
	Up: "↑", Down: "↓",
	FolderOpen: "▾", FolderClosed: "▸",
	Lock: "⚿", PasswordMask: "•",
	Sep: "·", Bar: "┃", Rule: "─", Ellipsis: "…",
	ProgressFull: '█', ProgressNone: '░',
}

var asciiGlyphs = Glyphs{
	Cursor: ">", Checked: "x", Unchecked: " ", Partial: "~",
	OK: "ok", Fail: "x", Warn: "!", Info: "-", Queued: ".",
	Added: "+", Modified: "~", Removed: "-", Renamed: ">",
	Up: "^", Down: "v",
	FolderOpen: "v", FolderClosed: ">",
	Lock: "*", PasswordMask: "*",
	Sep: "|", Bar: "|", Rule: "-", Ellipsis: "...",
	ProgressFull: '#', ProgressNone: '-',
}

// asciiEnv reports whether HOIST_ASCII=1 or a C locale asks for ASCII output.
func asciiEnv(env func(string) (string, bool)) bool {
	if v, _ := env("HOIST_ASCII"); v == "1" {
		return true
	}
	for _, k := range []string{"LC_ALL", "LC_CTYPE", "LANG"} {
		if v, _ := env(k); v != "" {
			return v == "C" || v == "POSIX" || !strings.Contains(strings.ToUpper(v), "UTF")
		}
	}
	return false
}
