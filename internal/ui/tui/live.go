package tui

import (
	"io"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/rasalas/hoist/internal/ui/theme"
	"github.com/rasalas/hoist/internal/ui/view"
)

// Live redraws a few lines at the bottom of the terminal (spinner, progress)
// while everything above stays ordinary scrollback. Keys are not echoed
// while it runs; ctrl+c still raises SIGINT for the caller's context.
type Live struct {
	out    io.Writer
	th     theme.Theme
	width  int
	frames []string

	mu      sync.Mutex
	render  func(spin string) []string
	drawn   int
	frame   int
	paused  bool
	stopped bool
	restore func()
	tty     *os.File
	stop    chan struct{}
	done    chan struct{}
}

// StartLive starts a live region on out, width cells wide.
func StartLive(out io.Writer, th theme.Theme, width int) *Live {
	sp := theme.NewSpinner(th)
	l := &Live{out: out, th: th, width: width, frames: sp.Spinner.Frames, stop: make(chan struct{}), done: make(chan struct{}), restore: func() {}}
	if f, err := os.Open("/dev/tty"); err == nil {
		l.tty = f
		l.restore = quiet(int(f.Fd()))
	}
	io.WriteString(out, "\x1b[?25l")
	go l.loop(sp.Spinner.FPS)
	return l
}

func (l *Live) loop(fps time.Duration) {
	defer close(l.done)
	t := time.NewTicker(fps)
	defer t.Stop()
	for {
		select {
		case <-l.stop:
			return
		case <-t.C:
			l.mu.Lock()
			l.frame++
			l.draw()
			l.mu.Unlock()
		}
	}
}

// Set replaces what the region shows; render gets the current spinner frame.
func (l *Live) Set(render func(spin string) []string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.render = render
	l.draw()
}

// Line is a convenience for a spinner followed by one line of text.
func (l *Live) Line(text string) {
	l.Set(func(spin string) []string { return []string{spin + " " + text} })
}

// Spin styles a spinner frame.
func (l *Live) spin() string {
	if len(l.frames) == 0 {
		return ""
	}
	return l.th.Styles.Spinner.Render(l.frames[l.frame%len(l.frames)])
}

func (l *Live) draw() {
	if l.paused || l.stopped || l.render == nil {
		return
	}
	lines := l.render(l.spin())
	var b strings.Builder
	l.erase(&b)
	for i, s := range lines {
		if i > 0 {
			b.WriteByte('\n')
		}
		// One cell short of the width so the terminal never wraps a line.
		b.WriteString(view.Fit(l.th, s, l.width-1))
	}
	l.drawn = len(lines)
	io.WriteString(l.out, b.String())
}

func (l *Live) erase(b *strings.Builder) {
	if l.drawn == 0 {
		return
	}
	b.WriteString("\r\x1b[2K")
	for i := 1; i < l.drawn; i++ {
		b.WriteString("\x1b[1A\x1b[2K")
	}
	l.drawn = 0
}

// Pause clears the region and gives the terminal back (for a prompt) until
// the returned function is called.
func (l *Live) Pause() (resume func()) {
	l.mu.Lock()
	defer l.mu.Unlock()
	var b strings.Builder
	l.erase(&b)
	b.WriteString("\x1b[?25h")
	io.WriteString(l.out, b.String())
	l.paused = true
	l.restore()
	return func() {
		l.mu.Lock()
		defer l.mu.Unlock()
		if l.tty != nil {
			l.restore = quiet(int(l.tty.Fd()))
		}
		l.paused = false
		io.WriteString(l.out, "\x1b[?25l")
		l.draw()
	}
}

// Stop clears the region, drops keys typed meanwhile and restores the
// terminal. It is safe to call twice.
func (l *Live) Stop() {
	l.mu.Lock()
	if l.stopped {
		l.mu.Unlock()
		return
	}
	l.stopped = true
	var b strings.Builder
	l.erase(&b)
	b.WriteString("\x1b[?25h")
	io.WriteString(l.out, b.String())
	if l.tty != nil {
		flush(int(l.tty.Fd()))
	}
	l.restore()
	l.mu.Unlock()
	close(l.stop)
	<-l.done
	if l.tty != nil {
		l.tty.Close()
	}
}
