//go:build windows

package console

import (
	"os"

	"golang.org/x/sys/windows"
)

// Gone closes its channel when the console that stdin or stdout was attached
// to at the call stops answering; nil when neither is a console.
func Gone(stop <-chan struct{}) <-chan struct{} {
	var handles []windows.Handle
	for _, f := range []*os.File{os.Stdin, os.Stdout} {
		var mode uint32
		if h := windows.Handle(f.Fd()); windows.GetConsoleMode(h, &mode) == nil {
			handles = append(handles, h)
		}
	}
	if len(handles) == 0 {
		return nil
	}
	return watch(stop, func() bool {
		for _, h := range handles {
			var mode uint32
			if windows.GetConsoleMode(h, &mode) != nil {
				return true
			}
		}
		return false
	}, every)
}
