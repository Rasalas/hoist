package tui

import (
	"fmt"
	"sync"
	"time"

	"github.com/rasalas/hoist/internal/deploy"
	"github.com/rasalas/hoist/internal/ui/format"
	"github.com/rasalas/hoist/internal/ui/theme"
	"github.com/rasalas/hoist/internal/ui/view"
)

// since is swapped by the golden tests.
var since = time.Since

// Progress turns deploy events into the two live lines shown during a run.
type Progress struct {
	th    theme.Theme
	live  *Live
	width int
	temp  bool
	total int64
	n     int
	start time.Time

	mu      sync.Mutex
	stage   deploy.Stage
	current string
	index   int
	done    map[int]int64 // bytes per finished or running item
	sent    int64
}

// NewProgress tracks a run of items whose uploads sum to total bytes.
func NewProgress(th theme.Theme, live *Live, width int, items []deploy.Item, temp bool) *Progress {
	p := &Progress{th: th, live: live, width: width, temp: temp, n: len(items), start: time.Now(), done: map[int]int64{}, stage: deploy.StageUpload}
	for _, it := range items {
		if it.Op == deploy.Upload {
			p.total += it.Size
		}
	}
	live.Set(p.render)
	return p
}

// StageTitle names a stage for progress and plain output.
func StageTitle(s deploy.Stage, temp bool) string {
	switch s {
	case deploy.StageClean:
		return "Removing leftover temp files"
	case deploy.StageUpload:
		if !temp {
			return "Uploading"
		}
		return "Uploading to temp names"
	case deploy.StageSwap:
		return "Renaming into place"
	case deploy.StageDelete:
		return "Deleting"
	case deploy.StageMarker:
		return "Writing the deploy marker"
	case deploy.StageRestore:
		return "Restoring originals from the backup"
	}
	return s.String()
}

// Event records a deploy event.
func (p *Progress) Event(e deploy.Event) {
	p.mu.Lock()
	p.stage = e.Stage
	if e.Index >= 0 {
		p.index = e.Index
		p.current = e.Item.Rel
		if e.Stage == deploy.StageUpload && e.Item.Op == deploy.Upload {
			p.done[e.Index] = e.Bytes
			if e.Status == deploy.Staged || e.Status == deploy.Done {
				p.done[e.Index] = e.Item.Size
			}
			p.sent = 0
			for _, b := range p.done {
				p.sent += b
			}
		}
	}
	p.mu.Unlock()
	p.live.Set(p.render)
}

func (p *Progress) render(spin string) []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	st, g := p.th.Styles, p.th.Glyphs
	title := StageTitle(p.stage, p.temp)
	head := spin + " " + st.Title.Render(title)
	if p.n > 0 && p.stage != deploy.StageMarker {
		head += "  " + st.Muted.Render(fmt.Sprintf("%d of %d", min(p.index+1, p.n), p.n))
	}
	if p.current != "" && p.stage != deploy.StageMarker {
		head += " " + st.Muted.Render(g.Sep) + " " + p.current
	}
	lines := []string{head}
	if p.total > 0 {
		pct := float64(p.sent) / float64(p.total)
		info := fmt.Sprintf("%s of %s", format.Size(p.sent), format.Size(p.total))
		if el := since(p.start); el > time.Second && p.sent > 0 {
			rate := float64(p.sent) / el.Seconds()
			info += fmt.Sprintf(" %s %s/s", g.Sep, format.Size(int64(rate)))
			if left := float64(p.total-p.sent) / rate; p.sent < p.total && left >= 1 {
				info += fmt.Sprintf(" %s %s left", g.Sep, format.Duration(time.Duration(left*float64(time.Second))))
			}
		}
		barW := max(10, min(40, p.width-5-len([]rune(info))))
		lines = append(lines, "  "+view.ProgressBar(p.th, pct, barW)+"  "+st.Muted.Render(info))
	}
	lines = append(lines, "  "+view.Hint(p.th, p.width-2, "ctrl+c", "stop (before the swap nothing changes)"))
	return lines
}
