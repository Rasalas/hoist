// Package console notices when the Windows console goes away: closing a
// Windows Terminal tab sends no hangup a blocked read would see (ADR 050).
package console

import "time"

// every is how often Gone looks at the console.
const every = 250 * time.Millisecond

// watch closes the returned channel once gone reports true; stop ends it.
func watch(stop <-chan struct{}, gone func() bool, every time.Duration) <-chan struct{} {
	out := make(chan struct{})
	go func() {
		t := time.NewTicker(every)
		defer t.Stop()
		for {
			select {
			case <-stop:
				return
			case <-t.C:
				if gone() {
					close(out)
					return
				}
			}
		}
	}()
	return out
}
