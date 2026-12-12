package app

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/rasalas/hoist/internal/config"
	"github.com/rasalas/hoist/internal/deploy"
	"github.com/rasalas/hoist/internal/meta"
)

// UnlockOptions are the flags of hoist unlock.
type UnlockOptions struct {
	Yes       bool
	TrustHost bool
}

// Unlock shows the deploy lock and removes it after confirmation (hoist
// unlock, ADR 030). It is confirmed like a push, except that a LIVE target
// without a terminal is refused: a lock expires on its own, so there is
// nothing to save as a plan.
func (a *App) Unlock(ctx context.Context, o UnlockOptions) error {
	s, err := a.LoadSession()
	if err != nil {
		return err
	}
	t := s.Target
	yes := o.Yes && !t.IsLive()
	if !a.asks() && !yes {
		kind := deploy.ConfirmNone
		if o.Yes {
			kind = deploy.ConfirmYes
		}
		if deploy.CanConfirm(t.IsLive(), kind) != nil {
			return a.refuseUnlock(t.IsLive())
		}
	}
	a.header("unlock", s)
	defer a.emit(Idle{})
	c, err := a.connect(ctx, t, o.TrustHost)
	if err != nil {
		return Failure(err)
	}
	defer c.Close()
	store := meta.Store{C: c, Root: t.RemoteRoot}
	a.emit(Busy{Text: "Reading the deploy lock"})
	l, err := store.ReadLock(ctx)
	a.emit(Idle{})
	a.targetCard(s, c.status())
	damaged := err != nil
	if damaged && !isDamagedLock(err) {
		return Failure(err)
	}
	if l == nil && !damaged {
		a.emit(Remark{Text: "No deploy lock on " + t.Name + ".", Gap: true})
		return nil
	}
	p := Plan{Title: "Lock", Meta: []string{meta.LockPath(t.RemoteRoot)}}
	if damaged {
		p.Notes = append(p.Notes, warnNote("the lock file is damaged: "+err.Error()))
	} else {
		now := a.RT.now()
		p.Notes = append(p.Notes, textNote("held by "+lockSummary(l)))
		if l.Expired(now) {
			p.Notes = append(p.Notes, muted("expired at "+l.ExpiresAt.UTC().Format("2006-01-02 15:04 UTC")+"; the next run takes it over anyway"))
		} else {
			p.Notes = append(p.Notes, warnNote("expires at "+l.ExpiresAt.UTC().Format("2006-01-02 15:04 UTC")+
				fmt.Sprintf(" (in %s) unless that run renews it; remove it only if that run died", l.ExpiresAt.Sub(now).Round(time.Second))))
		}
	}
	a.emit(PlanCard{Plan: p, Asks: !yes})
	question := "Remove the deploy lock on " + t.Name + "?"
	if !yes {
		_, ok, err := a.Ask.Review(ctx, Review{Verb: "Unlock", Target: t.Name, Env: EnvLabel(t), Plan: p, Extra: 1,
			Ask: func(int, int, int64) string { return question }})
		if err != nil {
			return err
		}
		if !ok {
			// No review in this audience: ask yes or no.
			yesNo, err := a.Ask.YesNo(question, false)
			if err != nil {
				return a.refuseUnlock(t.IsLive())
			}
			if !yesNo {
				return ErrCancelled
			}
		}
	}
	// Remove only the lock that was shown: a new run may have taken it since.
	cur, err := store.ReadLock(ctx)
	if !damaged && (err != nil || cur == nil || cur.Token != l.Token) {
		a.emit(Message{Kind: MessageWarn, Title: []string{"The lock changed since it was shown"}, Notes: []Note{muted("nothing was removed; run hoist unlock again")}})
		return Silent(ExitFailure)
	}
	if err := store.RemoveLock(ctx); err != nil {
		return Failure(err)
	}
	a.emit(Message{Kind: MessageOK, Title: []string{"Removed the deploy lock"}, Notes: a.unlockLeftovers(ctx, store, t)})
	return nil
}

// unlockLeftovers names what the run that held the lock may have left: temp
// files in .hoist/ and PHP agent scripts in the web root (ADR 052).
func (a *App) unlockLeftovers(ctx context.Context, store meta.Store, t *config.Target) []Note {
	var found []string
	if st, err := store.ReadState(ctx); err == nil {
		found = append(found, st.Leftovers...)
	}
	if es, err := store.C.List(ctx, t.WebRoot()); err == nil {
		for _, e := range es {
			if !e.IsDir && (meta.IsAgentScript(e.Name) || meta.IsOpcacheScript(e.Name)) {
				found = append(found, e.Path)
			}
		}
	}
	if len(found) == 0 {
		return nil
	}
	notes := []Note{warnNote(fmt.Sprintf("the run that held it left %d %s; hoist clean removes them", len(found), plural(len(found), "file")))}
	for _, p := range found {
		notes = append(notes, muted(p))
	}
	return notes
}

func isDamagedLock(err error) bool { return errors.Is(err, meta.ErrDamagedLock) }

// refuseUnlock explains why nobody can confirm the removal (exit 2).
func (a *App) refuseUnlock(live bool) error {
	if live {
		a.emit(Fail{Text: "refusing to remove the deploy lock of a LIVE target without a terminal to confirm on.",
			Lines: []string{fmt.Sprintf("A lock expires %s after its last renewal and the next run takes it over; wait, or run hoist unlock in a terminal.", meta.LockTTL)}})
		return Silent(ExitUsage)
	}
	a.emit(Fail{Text: "refusing to remove the deploy lock without confirmation.", Lines: []string{"Re-run with --yes."}})
	return Silent(ExitUsage)
}
