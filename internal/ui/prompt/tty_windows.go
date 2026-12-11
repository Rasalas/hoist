//go:build windows

package prompt

import (
	"os"

	"golang.org/x/sys/windows"
)

// openTerminal opens the console: Windows has no /dev/tty, and its console
// reads and writes through separate handles. A console stdin is read
// directly, as cancelreader can interrupt a read only there.
func openTerminal() (terminal, error) {
	out, err := os.OpenFile("CONOUT$", os.O_RDWR, 0)
	if err != nil {
		return terminal{}, err
	}
	var mode uint32
	if windows.GetConsoleMode(windows.Handle(os.Stdin.Fd()), &mode) == nil {
		return terminal{in: os.Stdin, out: out, stdin: true}, nil
	}
	in, err := os.OpenFile("CONIN$", os.O_RDWR, 0)
	if err != nil {
		out.Close()
		return terminal{}, err
	}
	return terminal{in: in, out: out}, nil
}
