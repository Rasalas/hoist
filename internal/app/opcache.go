package app

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"

	"github.com/rasalas/hoist/internal/config"
	"github.com/rasalas/hoist/internal/deploy"
	"github.com/rasalas/hoist/internal/remote"
)

// opcacheTask is opcache:reset without opcache_reset (ADR 042): a single-use
// script in the web root, requested once through url.
func (a *App) opcacheTask(ctx context.Context, t *config.Target, c remote.Client, line func(string)) error {
	base, err := url.Parse(t.SiteURL)
	if err != nil || base.Host == "" {
		return fmt.Errorf("opcache:reset needs url to reach the web root: %q is not a URL", t.SiteURL)
	}
	web := t.WebRoot()
	return deploy.OpcacheReset(ctx, c, web, func(ctx context.Context, name, token string) error {
		u := siteURL(base, name)
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
		if err != nil {
			return err
		}
		req.Header.Set(deploy.OpcacheHeader, token)
		resp, err := a.RT.httpClient().Do(req)
		if err != nil {
			return fmt.Errorf("request the OPcache script: %w", err)
		}
		defer resp.Body.Close()
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		answer := strings.TrimSpace(string(body))
		if resp.StatusCode != http.StatusOK {
			return fmt.Errorf("%s answered %s: url must serve %s, and PHP must run there", base.Redacted(), resp.Status, web)
		}
		switch answer {
		case deploy.OpcacheOK:
			line("OPcache reset through " + base.Redacted())
			return nil
		case deploy.OpcacheOff, deploy.OpcacheMissing:
			line("OPcache is not enabled for the web server; nothing to reset")
			return nil
		case deploy.OpcacheDenied:
			return fmt.Errorf("opcache_reset() was refused (opcache.restrict_api?); set opcache_reset to a command that resets PHP-FPM")
		}
		return fmt.Errorf("%s did not run the OPcache script (is PHP served there?)", base.Redacted())
	})
}
