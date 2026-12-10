package app

import (
	"fmt"

	"github.com/rasalas/hoist/internal/config"
	"github.com/rasalas/hoist/internal/deploy"
)

// StrategyFor picks how runs reach a target (ADR 027): the target's
// strategy key, or, by default, the one its protocol supports.
func StrategyFor(t *config.Target) (deploy.Strategy, error) {
	if t.IsReleases() {
		return deploy.Releases{}, nil
	}
	switch t.Strategy {
	case "", config.StrategyAuto:
		switch t.Protocol {
		case config.FTP, config.FTPS, config.FTPSImplicit, config.SFTP, config.SSH:
			return deploy.FilePhase{}, nil
		}
		return nil, fmt.Errorf("target %q: no deploy strategy for protocol %q", t.Name, t.Protocol)
	case config.StrategyFilePhase:
		return deploy.FilePhase{}, nil
	}
	return nil, fmt.Errorf("target %q: unknown strategy %q", t.Name, t.Strategy)
}

// RollbackStrategy is the strategy that made backup m; it plans the undo.
func RollbackStrategy(m *deploy.Manifest) (deploy.Strategy, error) {
	return deploy.StrategyOf(m)
}

// refuseReleases stops commands that do not handle release targets yet (exit 2).
func refuseReleases(t *config.Target, command string) error {
	if !t.IsReleases() {
		return nil
	}
	return Usagef("hoist %s does not handle release targets yet (target %s deploys release folders); hoist push and hoist rollback do", command, t.Name)
}

// notOnReleases refuses command on the selected target when it deploys
// releases; other errors surface later in the command itself.
func (a *App) notOnReleases(command string) error {
	p, err := a.LoadProject()
	if err != nil {
		return nil
	}
	t, err := p.Target(a.TargetName)
	if err != nil {
		return nil
	}
	return refuseReleases(t, command)
}
