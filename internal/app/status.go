package app

import (
	"context"
	"fmt"

	"github.com/rasalas/hoist/internal/remote"
)

// StatusOptions are the flags of hoist status.
type StatusOptions struct {
	Range     Range
	Paths     []string
	TrustHost bool
	Offline   bool
}

// Status lists what changed since the base (hoist status).
func (a *App) Status(ctx context.Context, o StatusOptions) error {
	pl, err := a.newPlanned(o.Range, o.Paths)
	if err != nil {
		return err
	}
	defer pl.close()
	a.header("status", pl.sess)
	var connected []Note
	if pl.wantsMarker() && !o.Offline {
		connected, err = a.readMarker(ctx, pl, o.TrustHost)
		if err != nil {
			// After ctrl+c the merge-base would hide the abort.
			if pl.rf.Since == "remote" || ctx.Err() != nil {
				return Failure(remote.Interrupted(ctx, err))
			}
			a.emit(Warn{Text: "could not read the deploy marker (" + err.Error() + "); falling back to the merge-base. --offline skips the connection.", Now: true})
		}
	}
	if err := pl.build(); err != nil {
		return err
	}
	t := pl.sess.Target
	// A release is rebuilt whole; its uncommitted files are not re-uploaded one by one.
	if !t.IsReleases() {
		if err := pl.addOverlay(); err != nil {
			return Failure(err)
		}
	}
	status := offlineStatus(pl)
	if connected != nil {
		marker := markerNotes(pl.marker, pl.markerRead)
		if t.IsReleases() {
			marker = append(liveNotes(pl.marker, pl.live), pl.docroot...)
		}
		status = append(append(connected, marker...), a.foreignLock(pl.state.Lock)...)
	}
	a.targetCard(pl.sess, status)
	notes := append(planNotes(pl, nil), pl.overlayNotes(false, true)...)
	if t.IsReleases() && connected != nil {
		notes = append(notes, muted("a push builds a whole new release from HEAD; these are the changes since the deployed commit"))
	}
	notes = append(notes, taskSummary(t)...)
	plan := offlinePlan(pl, false, false, notes)
	left, err := pl.pulledConflicts(plan)
	if err != nil {
		a.emit(Warn{Text: err.Error()})
	}
	for _, c := range left {
		plan.Notes = append(plan.Notes, badNote(fmt.Sprintf("hoist pull left conflict markers in %s, line %d: the next push includes the file and stops until it is resolved", c.Path, c.Line)))
	}
	a.emit(PlanCard{Plan: plan})
	rep := pl.report("status")
	rep.Conflicts = append(rowConflicts(plan), left...)
	if l := pl.state.Lock; l != nil && !l.Expired(a.RT.now()) {
		rep.Lock = l
	}
	sr := &StatusReport{PlanReport: rep, Tasks: hookTasks(t)}
	if rs := pl.live; rs != nil {
		sr.Release, sr.ReleaseRecord = rs.Current, rs.Record
	}
	a.emit(Report{Doc: sr})
	return nil
}

// readMarker connects, reads the deploy marker and disconnects. It returns
// the login and transport for the target card.
func (a *App) readMarker(ctx context.Context, pl *planned, trust bool) ([]Note, error) {
	defer a.emit(Idle{})
	c, err := a.connect(ctx, pl.sess.Target, trust)
	if err != nil {
		return nil, err
	}
	defer c.Close()
	a.emit(Busy{Text: "Reading the deploy marker"})
	if err := pl.readMarker(ctx, c); err != nil {
		return nil, err
	}
	if t := pl.sess.Target; t.IsReleases() {
		rs, err := liveRelease(ctx, c, t)
		if err != nil {
			return nil, releaseErr(t, err)
		}
		pl.live, pl.docroot = rs, docrootNotes(ctx, c, t)
	}
	return c.status(), nil
}
