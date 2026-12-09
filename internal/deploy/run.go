package deploy

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path"
	"time"

	"github.com/rasalas/hoist/internal/remote"
)

// Status of an item during a run.
type Status int

const (
	Queued Status = iota
	Running
	Done
	Failed
	Skipped // not attempted because the run was aborted
)

// Event reports progress of one item.
type Event struct {
	Index  int
	Item   Item
	Status Status
	Bytes  int64 // bytes sent so far (uploads)
	Err    error
	Took   time.Duration
}

// Result is the outcome of one item.
type Result struct {
	Item   Item
	Status Status
	Err    error
	Took   time.Duration
}

// Summary counts results.
type Summary struct {
	Uploaded, Deleted, Failed, Skipped int
	Bytes                              int64
}

// Summarize counts results by outcome.
func Summarize(rs []Result) Summary {
	var s Summary
	for _, r := range rs {
		switch {
		case r.Status == Failed:
			s.Failed++
		case r.Status == Skipped:
			s.Skipped++
		case r.Item.Op == Delete:
			s.Deleted++
		default:
			s.Uploaded++
			s.Bytes += r.Item.Size
		}
	}
	return s
}

// OK reports whether every item succeeded.
func (s Summary) OK() bool { return s.Failed == 0 && s.Skipped == 0 }

// Run executes items in order. Cancelling ctx stops after the current item;
// the remaining ones are reported as Skipped.
func Run(ctx context.Context, c remote.Client, items []Item, temp bool, on func(Event)) []Result {
	if on == nil {
		on = func(Event) {}
	}
	results := make([]Result, len(items))
	for i, it := range items {
		if ctx.Err() != nil {
			results[i] = Result{Item: it, Status: Skipped}
			on(Event{Index: i, Item: it, Status: Skipped})
			continue
		}
		on(Event{Index: i, Item: it, Status: Running})
		start := time.Now()
		var err error
		if it.Op == Delete {
			// Already gone is what we wanted.
			if err = c.Remove(it.Remote); errors.Is(err, fs.ErrNotExist) {
				err = nil
			}
		} else {
			err = upload(c, it, temp, func(sent int64) {
				on(Event{Index: i, Item: it, Status: Running, Bytes: sent})
			})
		}
		r := Result{Item: it, Status: Done, Took: time.Since(start)}
		if err != nil {
			r.Status, r.Err = Failed, err
		}
		results[i] = r
		on(Event{Index: i, Item: it, Status: r.Status, Err: err, Took: r.Took, Bytes: it.Size})
	}
	return results
}

func upload(c remote.Client, it Item, temp bool, progress func(int64)) error {
	if dir := path.Dir(it.Remote); dir != "." && dir != "/" {
		if err := c.MkdirAll(dir); err != nil {
			return err
		}
	}
	f, err := os.Open(it.Local)
	if err != nil {
		return err
	}
	defer f.Close()
	var sent int64
	r := remote.WithProgress(f, func(n int64) {
		sent += n
		progress(sent)
	})
	return c.Upload(r, it.Remote, temp)
}
