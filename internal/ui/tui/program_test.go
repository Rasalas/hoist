package tui

import (
	"context"
	"errors"
	"io"
	"syscall"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
)

// A review left open must end like ctrl+c when its terminal goes away or
// the run is cancelled by a signal, never wait for keys that cannot come.
func TestReviewEndsWhenTheTerminalCloses(t *testing.T) {
	cases := map[string]func() (context.Context, io.Reader){
		"eof": func() (context.Context, io.Reader) {
			r, w := io.Pipe()
			go func() { time.Sleep(50 * time.Millisecond); w.Close() }()
			return context.Background(), r
		},
		"eio": func() (context.Context, io.Reader) {
			r, w := io.Pipe()
			go func() { time.Sleep(50 * time.Millisecond); w.CloseWithError(syscall.EIO) }()
			return context.Background(), r
		},
		"signal": func() (context.Context, io.Reader) {
			ctx, cancel := context.WithCancel(context.Background())
			time.AfterFunc(50*time.Millisecond, cancel)
			r, _ := io.Pipe()
			return ctx, r
		},
	}
	for name, setup := range cases {
		t.Run(name, func(t *testing.T) {
			ctx, in := setup()
			m := ready(ReviewInput{Verb: "Upload", Target: "prod", Env: "LIVE", Plan: sample(2)})
			done := make(chan error, 1)
			go func() {
				_, err := runWith(ctx, m, endMsg{}, tea.WithInput(readerInput{in}), tea.WithOutput(io.Discard))
				done <- err
			}()
			select {
			case err := <-done:
				if !errors.Is(err, ErrCancelled) {
					t.Fatalf("err = %v, want ErrCancelled", err)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("the review kept waiting for keys")
			}
			if m.ok {
				t.Error("a closed terminal confirmed the review")
			}
		})
	}
}
