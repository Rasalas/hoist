package view

import (
	"fmt"
	"time"

	"github.com/rasalas/hoist/internal/ui/format"
	"github.com/rasalas/hoist/internal/ui/theme"
)

// TaskState is how a task ended, for TaskLine.
type TaskState int

const (
	TaskDone TaskState = iota
	TaskWarned
	TaskFailed
	TaskSkipped
)

// TaskHead is "[2/4] laravel:migrate".
func TaskHead(th theme.Theme, i, n int, name string) string {
	return th.Styles.Muted.Render(fmt.Sprintf("[%d/%d]", i+1, n)) + " " + name
}

// TaskLine is the scrollback line of a finished task: "✓ laravel:migrate  4.6s".
func TaskLine(th theme.Theme, state TaskState, name, msg string, took time.Duration) string {
	st, g := th.Styles, th.Glyphs
	d := st.Muted.Render(format.Duration(took))
	switch state {
	case TaskWarned:
		return st.Warn.Render(g.Warn) + " " + name + "  " + st.Warn.Render(msg) + "  " + d
	case TaskFailed:
		return st.Fail.Render(g.Fail) + " " + st.Fail.Render(name) + "  " + st.Fail.Render(msg) + "  " + d
	case TaskSkipped:
		return st.Muted.Render(g.Info + " " + name + " skipped")
	}
	return st.OK.Render(g.OK) + " " + name + "  " + d
}

// StepLine is the scrollback line of a finished step of hoist's own, muted
// next to the tasks: "✓ Linked shared .env · storage/  0.1s".
func StepLine(th theme.Theme, text string, took time.Duration) string {
	st := th.Styles
	return st.OK.Render(th.Glyphs.OK) + " " + st.Muted.Render(text) + "  " + st.Muted.Render(format.Duration(took))
}

// TaskTail is a task's output below its failed line, indented and muted.
func TaskTail(th theme.Theme, lines []string, width int) []string {
	var out []string
	for _, l := range lines {
		out = append(out, "    "+th.Styles.Muted.Render(Fit(th, l, max(10, width-5))))
	}
	return out
}

// TaskRunning is the live region of a running task: spinner, name, time and
// the last lines it printed.
func TaskRunning(th theme.Theme, spin, head string, elapsed time.Duration, tail []string, width int) []string {
	h := spin + " " + head
	if elapsed >= time.Second {
		h += "  " + th.Styles.Muted.Render(format.Duration(elapsed.Truncate(time.Second)))
	}
	lines := append([]string{h}, TaskTail(th, tail, width)...)
	return append(lines, "  "+Hint(th, width-2, "ctrl+c", "stop the task"))
}
