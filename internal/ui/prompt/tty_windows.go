//go:build windows

package prompt

import "os"

// openTerminal opens the console: Windows has no /dev/tty, and its console
// reads and writes through separate handles.
func openTerminal() (terminal, error) {
	in, err := os.OpenFile("CONIN$", os.O_RDWR, 0)
	if err != nil {
		return terminal{}, err
	}
	out, err := os.OpenFile("CONOUT$", os.O_RDWR, 0)
	if err != nil {
		in.Close()
		return terminal{}, err
	}
	return terminal{in: in, out: out}, nil
}
