// Package prompt asks questions on the controlling terminal without a TUI.
package prompt

import (
	"bufio"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/rasalas/hoist/internal/remote"
	"github.com/rasalas/hoist/internal/secret"
	"golang.org/x/term"
)

// ErrNoTTY means there is no terminal to ask on.
var ErrNoTTY = errors.New("no terminal available for prompting")

func tty() (*os.File, error) {
	f, err := os.OpenFile("/dev/tty", os.O_RDWR, 0)
	if err != nil {
		return nil, ErrNoTTY
	}
	return f, nil
}

// Line asks a question and returns the trimmed answer.
func Line(question string) (string, error) {
	f, err := tty()
	if err != nil {
		return "", err
	}
	defer f.Close()
	fmt.Fprint(f, question)
	s, err := bufio.NewReader(f).ReadString('\n')
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(s), nil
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

// Terminal implements secret.Prompter and host key confirmation on /dev/tty.
type Terminal struct{}

// PromptSecret reads a password without echo.
func (Terminal) PromptSecret(req secret.Request, checked []secret.Check, canStore bool) (string, bool, error) {
	f, err := tty()
	if err != nil {
		return "", false, err
	}
	defer f.Close()
	for _, c := range checked {
		fmt.Fprintf(f, "  %s: %s\n", c.Source, c.Status)
	}
	fmt.Fprintf(f, "%s: ", req.Label)
	b, err := term.ReadPassword(int(f.Fd()))
	fmt.Fprintln(f)
	if err != nil {
		return "", false, err
	}
	store := false
	if canStore && len(b) > 0 {
		store, _ = YesNo("Save to macOS Keychain after a successful login?", false)
	}
	return string(b), store, nil
}

// ConfirmHostKey asks whether to trust an unknown SFTP host key.
func (Terminal) ConfirmHostKey(q remote.HostKeyQuestion) (bool, error) {
	return YesNo(fmt.Sprintf("Unknown host key for %s\n  %s %s\nTrust and save to hoist's known_hosts?", q.Host, q.Algorithm, q.Fingerprint), false)
}
