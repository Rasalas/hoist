package tui

import "os"

// FlushInput drops keys typed ahead, so a key pressed while the plan was
// still printing never answers the next question.
func FlushInput() {
	if f, err := os.Open("/dev/tty"); err == nil {
		flush(int(f.Fd()))
		f.Close()
	}
}
