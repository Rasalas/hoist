package app

import (
	"context"
	"errors"

	"github.com/rasalas/hoist/internal/remote"
	"github.com/rasalas/hoist/internal/task"
)

// opcacheTask is opcache:reset without opcache_reset on a server with a
// shell (ADR 042): a PHP agent that only resets OPcache, requested through url.
func (a *App) opcacheTask(ctx context.Context, s *Session, c remote.Client, sp task.Spec, line func(string)) (err error) {
	p := a.newPHPAgent(s, c, []task.Spec{sp})
	if p == nil {
		return errors.New("opcache:reset has no command")
	}
	defer func() {
		if serr := p.stop(context.WithoutCancel(ctx)); serr != nil {
			err = errors.Join(err, serr)
		}
	}()
	if err := p.start(ctx); err != nil {
		return err
	}
	return p.opcache(ctx, sp, line)
}
