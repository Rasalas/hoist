package tui

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"sync/atomic"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/mattn/go-isatty"
)

// errHangup means the terminal went away while a program read from it.
var errHangup = errors.New("the terminal was closed")

// run runs a program on the terminal. It ends like ctrl+c (ErrCancelled)
// when ctx ends (SIGHUP, SIGTERM) or reading the terminal fails (EOF, EIO).
func run(ctx context.Context, m tea.Model) (tea.Model, error) {
	var opts []tea.ProgramOption
	if isatty.IsTerminal(os.Stdin.Fd()) {
		opts = append(opts, tea.WithInput(hangupInput{os.Stdin}))
	}
	if !isatty.IsTerminal(os.Stdout.Fd()) {
		return runWith(ctx, m, opts...)
	}
	narrowed := new(atomic.Bool)
	final, err := runWith(ctx, reflowModel{Model: m, narrowed: narrowed}, append(opts, tea.WithOutput(reflowOutput{os.Stdout, narrowed}))...)
	if rm, ok := final.(reflowModel); ok {
		final = rm.Model
	}
	return final, err
}

func runWith(ctx context.Context, m tea.Model, opts ...tea.ProgramOption) (tea.Model, error) {
	final, err := tea.NewProgram(m, append([]tea.ProgramOption{tea.WithContext(ctx)}, opts...)...).Run()
	switch {
	case err == nil:
		return final, nil
	case errors.Is(err, tea.ErrInterrupted), errors.Is(err, errHangup),
		errors.Is(err, tea.ErrProgramKilled) && ctx.Err() != nil:
		return final, fmt.Errorf("%w: %w", ErrCancelled, err)
	}
	return final, err
}

// hangupInput turns the end of the terminal's input into an error; Bubble
// Tea would otherwise keep waiting for keys that never come.
type hangupInput struct{ *os.File }

func (h hangupInput) Read(p []byte) (int, error) { return hungUp(h.File.Read(p)) }

// readerInput is hangupInput for tests.
type readerInput struct{ io.Reader }

func (r readerInput) Read(p []byte) (int, error) { return hungUp(r.Reader.Read(p)) }

// hungUp hides io.EOF in the error, as Bubble Tea ignores an EOF.
func hungUp(n int, err error) (int, error) {
	if err != nil && n == 0 {
		return 0, fmt.Errorf("%w: %v", errHangup, err)
	}
	return n, nil
}
