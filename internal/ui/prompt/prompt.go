// Package prompt asks questions on the controlling terminal without a TUI.
//
// Input is read in raw mode so ctrl+c aborts every question at once, even
// while a caller has turned SIGINT into a context cancellation.
package prompt

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"unicode/utf8"

	"github.com/muesli/cancelreader"
	"github.com/rasalas/hoist/internal/remote"
	"github.com/rasalas/hoist/internal/secret"
	"golang.org/x/term"
)

var (
	// ErrNoTTY means there is no terminal to ask on.
	ErrNoTTY = errors.New("no terminal available for prompting")
	// ErrInterrupted means the user pressed ctrl+c (or ctrl+d on an empty line).
	ErrInterrupted = errors.New("interrupted")
)

// terminal is where questions go: one file on Unix, two on Windows.
type terminal struct{ in, out *os.File }

func (t terminal) Close() {
	t.in.Close()
	if t.out != t.in {
		t.out.Close()
	}
}

func tty() (terminal, error) {
	t, err := openTerminal()
	if err != nil {
		return terminal{}, ErrNoTTY
	}
	return t, nil
}

// ask prints question and reads one line from the terminal in raw mode.
func ask(question string, echo bool) (string, error) {
	t, err := tty()
	if err != nil {
		return "", err
	}
	defer t.Close()
	fmt.Fprint(t.out, question)
	fd := int(t.in.Fd())
	if st, err := term.MakeRaw(fd); err == nil {
		defer term.Restore(fd, st) //nolint:errcheck // best effort on the way out
	}
	in, stop := hangups(t.in)
	defer stop()
	return ReadLine(in, t.out, echo)
}

// hangups makes a read from f end when SIGHUP or SIGTERM arrives; a
// raw-mode prompt would otherwise outlive the run that asked.
func hangups(f *os.File) (io.Reader, func()) {
	cr, err := cancelreader.NewReader(f)
	if err != nil {
		return f, func() {}
	}
	ch := make(chan os.Signal, 1)
	signal.Notify(ch, syscall.SIGHUP, syscall.SIGTERM)
	done := make(chan struct{})
	go func() {
		select {
		case <-ch:
			cr.Cancel()
		case <-done:
		}
	}()
	return cr, func() {
		signal.Stop(ch)
		close(done)
		cr.Close()
	}
}

// ReadLine reads one line from a terminal in raw mode: enter ends it,
// backspace and ctrl+u edit it, ctrl+c and ctrl+d (on an empty line) return
// ErrInterrupted. Without echo nothing is written back (passwords).
func ReadLine(in io.Reader, out io.Writer, echo bool) (string, error) {
	var line []byte
	buf := make([]byte, 1)
	esc := 0 // 1: after ESC, 2: inside a CSI/SS3 sequence (arrow keys are ignored)
	for {
		n, err := in.Read(buf)
		if n == 0 {
			if err == nil {
				continue
			}
			if errors.Is(err, io.EOF) && len(line) > 0 {
				return string(line), nil
			}
			fmt.Fprint(out, "\r\n")
			if errors.Is(err, io.EOF) {
				return "", ErrInterrupted
			}
			// A closed terminal (EIO) or a hangup ends the question like ctrl+c.
			return "", fmt.Errorf("%w: %w", ErrInterrupted, err)
		}
		b := buf[0]
		switch esc {
		case 1:
			esc = 0
			if b == '[' || b == 'O' {
				esc = 2
			}
			continue
		case 2:
			if b >= '@' && b <= '~' {
				esc = 0
			}
			continue
		}
		switch {
		case b == '\r' || b == '\n':
			fmt.Fprint(out, "\r\n")
			return string(line), nil
		case b == 3: // ctrl+c
			fmt.Fprint(out, "^C\r\n")
			return "", ErrInterrupted
		case b == 4: // ctrl+d
			if len(line) == 0 {
				fmt.Fprint(out, "\r\n")
				return "", ErrInterrupted
			}
		case b == 127 || b == 8:
			if len(line) > 0 {
				_, size := utf8.DecodeLastRune(line)
				line = line[:len(line)-size]
				if echo {
					fmt.Fprint(out, "\b \b")
				}
			}
		case b == 21: // ctrl+u
			if echo {
				fmt.Fprint(out, strings.Repeat("\b \b", utf8.RuneCount(line)))
			}
			line = line[:0]
		case b == 27:
			esc = 1
		case b < 32:
		default:
			line = append(line, b)
			if echo {
				_, _ = out.Write(buf)
			}
		}
	}
}

// Line asks a question and returns the trimmed answer.
func Line(question string) (string, error) {
	s, err := ask(question, true)
	return strings.TrimSpace(s), err
}

// YesNo asks a y/n question.
func YesNo(question string, def bool) (bool, error) {
	hint := " [y/N] "
	if def {
		hint = " [Y/n] "
	}
	a, err := Line(question + hint)
	if err != nil {
		return false, err
	}
	switch strings.ToLower(a) {
	case "":
		return def, nil
	case "y", "yes", "j", "ja":
		return true, nil
	default:
		return false, nil
	}
}

// Terminal implements secret.Prompter and host key confirmation on the
// terminal (/dev/tty, the console on Windows).
type Terminal struct{}

// PromptSecret reads a password without echo.
func (Terminal) PromptSecret(req secret.Request, checked []secret.Check, canStore bool) (string, bool, error) {
	t, err := tty()
	if err != nil {
		return "", false, err
	}
	for _, c := range checked {
		fmt.Fprintf(t.out, "  %s: %s\n", c.Source, c.Status)
	}
	t.Close()
	pw, err := ask("  "+req.Label+": ", false)
	if err != nil {
		return "", false, err
	}
	store := false
	if canStore && pw != "" {
		if store, err = YesNo("  Save to the "+req.Store+" after a successful login?", false); err != nil {
			return "", false, err
		}
	}
	return pw, store, nil
}

// ConfirmHostKey asks whether to trust an unknown SFTP host key.
func (Terminal) ConfirmHostKey(q remote.HostKeyQuestion) (bool, error) {
	return YesNo(fmt.Sprintf("  Unknown host key for %s\n    %s %s\n  Trust and save to hoist's known_hosts?", q.Host, q.Algorithm, q.Fingerprint), false)
}
