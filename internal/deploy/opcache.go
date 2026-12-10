package deploy

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"strings"
	"time"

	"github.com/rasalas/hoist/internal/meta"
	"github.com/rasalas/hoist/internal/remote"
)

// Answers of the OPcache script (ADR 042).
const (
	OpcacheOK      = "hoist-opcache-ok"
	OpcacheOff     = "hoist-opcache-off"     // OPcache is not enabled for the web server
	OpcacheDenied  = "hoist-opcache-denied"  // opcache_reset() refused, e.g. opcache.restrict_api
	OpcacheMissing = "hoist-opcache-missing" // no OPcache extension
)

// OpcacheHeader carries the script's token; a header stays out of access logs.
const OpcacheHeader = "X-Hoist-Token"

// opcacheScript checks the token, removes itself and resets OPcache.
func opcacheScript(token string) string {
	return `<?php
$t = isset($_SERVER['HTTP_X_HOIST_TOKEN']) ? (string) $_SERVER['HTTP_X_HOIST_TOKEN'] : '';
if (!hash_equals('` + token + `', $t)) { http_response_code(404); exit; }
@unlink(__FILE__);
header('Content-Type: text/plain');
header('Cache-Control: no-store');
if (!function_exists('opcache_reset')) { echo '` + OpcacheMissing + `'; exit; }
if (!ini_get('opcache.enable')) { echo '` + OpcacheOff + `'; exit; }
echo opcache_reset() ? '` + OpcacheOK + `' : '` + OpcacheDenied + `';
`
}

// OpcacheReset resets PHP-FPM's OPcache through the web server: it uploads a
// single-use script with a random name and token to webRoot, calls fetch once
// with the script's name and token, and removes the script on every path.
// It runs only inside an approved run's tasks.
func OpcacheReset(ctx context.Context, c remote.Client, webRoot string, fetch func(ctx context.Context, name, token string) error) (err error) {
	id, token := make([]byte, 16), make([]byte, 32)
	if _, err := rand.Read(id); err != nil {
		return err
	}
	if _, err := rand.Read(token); err != nil {
		return err
	}
	p := meta.OpcacheScript(webRoot, hex.EncodeToString(id))
	tok := hex.EncodeToString(token)
	defer func() {
		// Also after a timeout or ctrl+c: the script must not outlive the run.
		rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer cancel()
		rerr := c.Remove(rctx, p)
		if rerr == nil || errors.Is(rerr, fs.ErrNotExist) {
			return
		}
		if _, serr := c.Stat(rctx, p); errors.Is(serr, fs.ErrNotExist) {
			return
		}
		err = errors.Join(err, fmt.Errorf("could not remove %s (%v); hoist clean removes it", p, rerr))
	}()
	if err := c.Upload(ctx, strings.NewReader(opcacheScript(tok)), p); err != nil {
		return fmt.Errorf("upload the OPcache script: %w", err)
	}
	return fetch(ctx, p[strings.LastIndex(p, "/")+1:], tok)
}
