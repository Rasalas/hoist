//go:build !windows

package console

// Gone never fires outside Windows: a closed terminal sends SIGHUP there.
func Gone(<-chan struct{}) <-chan struct{} { return nil }
