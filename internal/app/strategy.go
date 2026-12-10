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
