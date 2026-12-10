package app

import (
	"testing"

	"github.com/rasalas/hoist/internal/config"
	"github.com/rasalas/hoist/internal/deploy"
	"github.com/rasalas/hoist/internal/meta"
	"github.com/rasalas/hoist/internal/remote"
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
	if s, err := StrategyFor(&config.Target{Name: "t", Protocol: config.SSH, Strategy: config.StrategyFilePhase}); err != nil || s.Name() != deploy.FilePhaseName {
		t.Errorf("filephase over ssh: %v, %v", s, err)
	}
	for _, key := range []string{"", config.StrategyAuto, config.StrategyReleases} {
		if s, err := StrategyFor(&config.Target{Name: "t", Protocol: config.SSH, Strategy: key}); err != nil || s.Name() != deploy.ReleasesName {
			t.Errorf("releases %q: %v, %v", key, s, err)
		}
	}
	if s, err := RollbackStrategy(&deploy.Manifest{ID: "x", Strategy: deploy.ReleasesName}); err != nil || s.Name() != deploy.ReleasesName {
		t.Errorf("release backups: %v, %v", s, err)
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

func TestLayoutNamesMatchMeta(t *testing.T) {
	r := &config.Target{Protocol: config.SSH, RemoteRoot: "app"}
	if r.LiveRoot() != meta.CurrentPath("app") || r.SharedRoot() != remote.Join("app", meta.SharedDir) {
		t.Errorf("config %q %q, meta %q %q", r.LiveRoot(), r.SharedRoot(), meta.CurrentPath("app"), meta.SharedDir)
	}
}
