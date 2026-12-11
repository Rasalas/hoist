package deploy

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"io/fs"
	"time"

	"github.com/rasalas/hoist/internal/meta"
	"github.com/rasalas/hoist/internal/remote"
)

// DefaultRetryDelays are the waits before each new attempt of a phase-1
// upload after a lost connection.
var DefaultRetryDelays = []time.Duration{2 * time.Second, 5 * time.Second, 10 * time.Second}

func (r *runner) delays() []time.Duration {
	if r.job.RetryDelays != nil {
		return r.job.RetryDelays
	}
	return DefaultRetryDelays
}

func (r *runner) warn(f string, a ...any) { r.warnings = append(r.warnings, fmt.Sprintf(f, a...)) }

// putRetry is put for phase 1: after a transient network error the
// session is redialled and the upload repeated from the start, a few times
// with growing waits. Temp names are not live, so repeating it is safe.
func (r *runner) putRetry(i int, it Item, dest string) error {
	delays := r.delays()
	for attempt := 0; ; attempt++ {
		err := r.put(i, it, dest)
		if err == nil && attempt > 0 {
			r.warn("the connection failed while uploading %s; hoist reconnected and uploaded it again", it.Rel)
		}
		if err == nil || !remote.Transient(err) {
			return err
		}
		if attempt >= len(delays) {
			ne := &remote.NetError{Op: "upload", Path: dest, Err: err}
			if errors.As(err, &ne) {
				ne = &remote.NetError{Op: ne.Op, Path: ne.Path, Err: ne.Err}
			}
			ne.Attempts = attempt + 1
			return ne
		}
		rd, ok := remote.AsRedialer(r.c)
		if !ok {
			return err
		}
		select {
		case <-r.ctx.Done():
			return err
		case <-time.After(delays[attempt]):
		}
		if rerr := rd.Reconnect(r.ctx); rerr != nil && attempt+1 >= len(delays) {
			return fmt.Errorf("%w; reconnecting failed: %v", err, rerr)
		}
	}
}

// reconnect redials once after a lost connection in phase 2, so the run
// can check where it stands or restore.
func (r *runner) reconnect() error {
	rd, ok := remote.AsRedialer(r.c)
	if !ok {
		return errors.New("the client cannot reconnect")
	}
	err := rd.Reconnect(r.live)
	for _, d := range r.delays() {
		if err == nil {
			return nil
		}
		time.Sleep(d)
		err = rd.Reconnect(r.live)
	}
	return err
}

// recoverSwap decides, after a lost connection during a rename, whether the
// rename happened: the temp file gone and the target holding exactly what
// was uploaded means yes; the temp file still there means no, and the rename runs
// once more. Anything else is a failure the restore path handles.
func (r *runner) recoverSwap(it Item, tmp string, cause error) error {
	if r.reconnect() != nil {
		return cause
	}
	aside := meta.AsideName(it.Remote, r.runID)
	_, terr := r.c.Stat(r.live, tmp)
	switch {
	case terr == nil:
		if err := meta.Replace(r.live, r.c, tmp, it.Remote, r.runID); err != nil {
			return err
		}
	case errors.Is(terr, fs.ErrNotExist):
		if !r.holds(it) {
			return cause
		}
	default:
		return cause
	}
	_ = r.c.Remove(r.live, aside)
	r.warn("the connection dropped while renaming %s into place; hoist reconnected and checked that it is in place", it.Rel)
	return nil
}

// holds reports whether the server file has exactly what this run uploaded.
func (r *runner) holds(it Item) bool {
	want, ok := r.sums[it.Remote]
	if !ok {
		return false
	}
	h := sha256.New()
	if err := r.c.Download(r.live, it.Remote, h, r.sizes[it.Remote]+1); err != nil {
		return false
	}
	return bytes.Equal(h.Sum(nil), want[:])
}

// recoverDelete checks after a lost connection whether a delete happened,
// and repeats it once if the file is still there.
func (r *runner) recoverDelete(it Item, cause error) error {
	if r.reconnect() != nil {
		return cause
	}
	if _, err := r.c.Stat(r.live, it.Remote); errors.Is(err, fs.ErrNotExist) {
		return nil
	} else if err != nil {
		return cause
	}
	if err := r.c.Remove(r.live, it.Remote); err != nil {
		return err
	}
	r.warn("the connection dropped while deleting %s; hoist reconnected and deleted it", it.Rel)
	return nil
}
