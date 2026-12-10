//go:build !windows

package prompt

import "os"

// openTerminal opens the controlling terminal.
func openTerminal() (terminal, error) {
	f, err := os.OpenFile("/dev/tty", os.O_RDWR, 0)
	if err != nil {
		return terminal{}, err
	}
	return terminal{in: f, out: f}, nil
}
