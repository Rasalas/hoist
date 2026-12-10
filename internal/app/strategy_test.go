package app

import (
	"testing"

	"github.com/rasalas/hoist/internal/config"
	"github.com/rasalas/hoist/internal/deploy"
)

func TestStrategyFor(t *testing.T) {
	for _, tc := range []struct{ protocol, key, want string }{
		{config.SFTP, "", deploy.FilePhaseName},
		{config.FTPS, config.StrategyAuto, deploy.FilePhaseName},
		{config.FTP, config.StrategyFilePhase, deploy.FilePhaseName},
	} {
		s, err := StrategyFor(&config.Target{Name: "t", Protocol: tc.protocol, Strategy: tc.key})
		if err != nil || s.Name() != tc.want {
			t.Errorf("%s/%q: %v, %v", tc.protocol, tc.key, s, err)
		}
	}
	if _, err := StrategyFor(&config.Target{Name: "t", Protocol: config.SFTP, Strategy: "zip"}); err == nil {
		t.Error("unknown strategy accepted")
	}
	if _, err := RollbackStrategy(&deploy.Manifest{ID: "x", Strategy: "sshrelease"}); err == nil {
		t.Error("a backup of an unknown strategy must not be rolled back")
	}
	if s, err := RollbackStrategy(&deploy.Manifest{ID: "x"}); err != nil || s.Name() != deploy.FilePhaseName {
		t.Errorf("old backups: %v, %v", s, err)
	}
}
