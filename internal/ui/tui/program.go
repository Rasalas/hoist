package tui

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/mattn/go-isatty"
)

// errHangup means the terminal went away while a program read from it.
var errHangup = errors.New("the terminal was closed")

// run runs a program on the terminal. It ends like ctrl+c (ErrCancelled)
// when ctx ends (SIGHUP, SIGTERM) or reading the terminal fails (EOF, EIO).
// A model that erases itself at the end gets end when ctx is done; with a
// nil end the program stops where it is.
func run(ctx context.Context, m tea.Model, end tea.Msg) (tea.Model, error) {
	var opts []tea.ProgramOption
	if isatty.IsTerminal(os.Stdin.Fd()) {
		opts = append(opts, tea.WithInput(hangupInput{os.Stdin}))
	}
	if !isatty.IsTerminal(os.Stdout.Fd()) {
		return runWith(ctx, m, end, opts...)
	}
	r := new(reflow)
	final, err := runWith(ctx, reflowModel{Model: m, r: r}, end, append(opts, tea.WithOutput(reflowOutput{os.Stdout, r}))...)
	if rm, ok := final.(reflowModel); ok {
		final = rm.Model
	}
	return final, err
}

func runWith(ctx context.Context, m tea.Model, end tea.Msg, opts ...tea.ProgramOption) (tea.Model, error) {
	if end == nil {
		opts = append(opts, tea.WithContext(ctx))
	} else {
		// Bubble Tea would quit on signals without telling the model; ctx ends for the same ones.
		opts = append(opts, tea.WithoutSignalHandler())
	}
	p := tea.NewProgram(m, opts...)
	if end != nil {
		stop := context.AfterFunc(ctx, func() { p.Send(end) })
		defer stop()
	}
	final, err := p.Run()
	switch {
	case err == nil && end != nil && ctx.Err() != nil:
		return final, fmt.Errorf("%w: %w", ErrCancelled, ctx.Err())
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
