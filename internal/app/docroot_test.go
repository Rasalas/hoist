package app

import (
	"testing"

	"github.com/rasalas/hoist/internal/config"
	"github.com/rasalas/hoist/internal/remote/remotetest"
)

func TestDocrootLink(t *testing.T) {
	c := remotetest.NewMem(nil)
	for _, tc := range []struct{ root, public, docroot, want string }{
		{"apps/shop", "public", "~/public_html", "apps/shop/current/public"},
		{"apps/shop", "", "~/www/html", "../apps/shop/current"},
		{"/srv/shop", "public", "/var/www/html", "../../srv/shop/current/public"},
		{"/srv/shop", "", "~/public_html", "/srv/shop/current"},
		{"apps/shop", "", "/var/www/html", "/apps/shop/current"}, // Mem's home is /
	} {
		tg := &config.Target{RemoteRoot: tc.root, PublicDir: tc.public, Docroot: tc.docroot, Strategy: config.StrategyReleases}
		if got := docrootLink(tg, c); got != tc.want {
			t.Errorf("%+v: got %q", tc, got)
		}
	}
}
