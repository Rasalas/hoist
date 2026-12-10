package deploy

import (
	"time"
)

// Status of an item during a run.
type Status int

const (
	Queued Status = iota
	Running
	Done
	Failed
	Skipped    // not attempted because the run was aborted or stopped
	Staged     // uploaded to a temp name, waiting for phase 2
	RolledBack // was live, then put back after a later failure
)

// Event reports progress of one item. Index is -1 for steps that belong to
// no item (cleanup, marker).
type Event struct {
	Stage  Stage
	Index  int
	Item   Item
	Status Status
	Bytes  int64 // bytes sent so far (uploads)
	Err    error
	Took   time.Duration
	// Detail describes a step without an item (a release id, a count).
	Detail string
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
	Uploaded, Deleted, Failed, Skipped, RolledBack int
	Bytes                                          int64
}

// Summarize counts results by outcome.
func Summarize(rs []Result) Summary {
	var s Summary
	for _, r := range rs {
		switch {
		case r.Status == Failed:
			s.Failed++
		case r.Status == Skipped || r.Status == Staged || r.Status == Queued:
			s.Skipped++
		case r.Status == RolledBack:
			s.RolledBack++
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
func (s Summary) OK() bool { return s.Failed == 0 && s.Skipped == 0 && s.RolledBack == 0 }
