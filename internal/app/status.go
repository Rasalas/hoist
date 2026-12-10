package app

import (
	"context"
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
	if err := a.notOnReleases("status"); err != nil {
		return err
	}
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
			if pl.rf.Since == "remote" {
				return Failure(err)
			}
			a.emit(Warn{Text: "could not read the deploy marker (" + err.Error() + "); falling back to the merge-base. --offline skips the connection.", Now: true})
		}
	}
	if err := pl.build(); err != nil {
		return err
	}
	if err := pl.addOverlay(); err != nil {
		return Failure(err)
	}
	status := offlineStatus(pl)
	if connected != nil {
		status = append(append(connected, markerNotes(pl.marker, pl.markerRead)...), a.foreignLock(pl.state.Lock)...)
	}
	a.targetCard(pl.sess, status)
	a.emit(PlanCard{Plan: offlinePlan(pl, false, false, append(planNotes(pl, nil), pl.overlayNotes(false, true)...))})
	rep := pl.report("status")
	if l := pl.state.Lock; l != nil && !l.Expired(a.RT.now()) {
		rep.Lock = l
	}
	a.emit(Report{Doc: &StatusReport{PlanReport: rep}})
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
	return c.status(), pl.readMarker(ctx, c)
}
