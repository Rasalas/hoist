package console

import (
	"sync/atomic"
	"testing"
	"time"
)

func TestWatch(t *testing.T) {
	var gone atomic.Bool
	stop := make(chan struct{})
	defer close(stop)
	ch := watch(stop, gone.Load, time.Millisecond)
	select {
	case <-ch:
		t.Fatal("fired while the console is there")
	case <-time.After(20 * time.Millisecond):
	}
	gone.Store(true)
	select {
	case <-ch:
	case <-time.After(5 * time.Second):
		t.Fatal("did not notice the console going away")
	}

	stopped := make(chan struct{})
	ch = watch(stopped, func() bool { return false }, time.Millisecond)
	close(stopped)
	select {
	case <-ch:
		t.Fatal("fired after stop")
	case <-time.After(20 * time.Millisecond):
	}
}
