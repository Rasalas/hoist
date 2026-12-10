package view

import (
	"fmt"
	"strings"

	"github.com/rasalas/hoist/internal/ui/theme"
)

// DiffLines styles a unified diff for a card or list: hunk headers in the
// brand color, added and removed lines on a tinted background as wide as
// width, file headers dropped. max > 0 limits the lines shown.
func DiffLines(th theme.Theme, diff string, width, limit int) []string {
	st := th.Styles
	var out []string
	src := strings.Split(strings.ReplaceAll(diff, "\t", "    "), "\n")
	shown := 0
	for i, l := range src {
		if strings.HasPrefix(l, "--- ") || strings.HasPrefix(l, "+++ ") {
			continue
		}
		if limit > 0 && shown == limit {
			rest := 0
			for _, r := range src[i:] {
				if !strings.HasPrefix(r, "--- ") && !strings.HasPrefix(r, "+++ ") {
					rest++
				}
			}
			out = append(out, st.Muted.Render(fmt.Sprintf("%s %d more %s", th.Glyphs.Ellipsis, rest, plural(rest, "line"))))
			break
		}
		shown++
		l = Fit(th, l, width)
		switch {
		case strings.HasPrefix(l, "@@"):
			out = append(out, st.DiffHunk.Render(l))
		case strings.HasPrefix(l, "+"):
			out = append(out, st.DiffAdd.Render(Pad(l, width)))
		case strings.HasPrefix(l, "-"):
			out = append(out, st.DiffDel.Render(Pad(l, width)))
		default:
			out = append(out, st.DiffContext.Render(l))
		}
	}
	return out
}
