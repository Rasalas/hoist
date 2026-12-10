package demo

import (
	"context"
	"time"
)

// pace slows the simulated server down like a real connection, so spinners
// and progress bars are visible; the zero value (--fast) does not wait.
type pace struct {
	latency   time.Duration // per request
	bytesPerS int           // transfer rate
}

// realistic is a small shared host seen from a home connection, sped up.
var realistic = pace{latency: 15 * time.Millisecond, bytesPerS: 512 << 10}

func (p pace) op(ctx context.Context) error { return p.sleep(ctx, p.latency) }

func (p pace) transfer(ctx context.Context, n int) error {
	d := p.latency
	if p.bytesPerS > 0 {
		d += time.Duration(int64(n) * int64(time.Second) / int64(p.bytesPerS))
	}
	return p.sleep(ctx, d)
}

// step is a pause between lines of a task's output.
func (p pace) step(ctx context.Context, d time.Duration) error {
	if p.latency == 0 {
		return ctx.Err()
	}
	return p.sleep(ctx, d)
}

func (p pace) sleep(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}
