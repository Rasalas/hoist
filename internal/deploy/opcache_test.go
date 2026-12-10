package deploy

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/rasalas/hoist/internal/meta"
	"github.com/rasalas/hoist/internal/remote/remotetest"
)

func TestOpcacheResetRemovesTheScript(t *testing.T) {
	for name, fetchErr := range map[string]error{"ok": nil, "failed": errors.New("500")} {
		mem := remotetest.NewMem(map[string]string{"/www/public/index.php": "x"})
		var seen string
		err := OpcacheReset(context.Background(), mem, "/www/public", func(_ context.Context, n, token string) error {
			seen = n
			content, ok := mem.Get("/www/public/" + n)
			if !ok || !strings.Contains(content, "hash_equals('"+token+"'") || len(token) != 64 {
				t.Errorf("%s: script %q token %q", name, content, token)
			}
			return fetchErr
		})
		if (fetchErr == nil && err != nil) || !errors.Is(err, fetchErr) {
			t.Errorf("%s: err %v", name, err)
		}
		if !meta.IsOpcacheScript(seen) || !meta.IsReserved("/www/public/"+seen) {
			t.Errorf("%s: name %q not reserved", name, seen)
		}
		if _, ok := mem.Get("/www/public/" + seen); ok {
			t.Errorf("%s: script left on the server", name)
		}
	}
}

func TestOpcacheResetRemovesTheScriptAfterCancel(t *testing.T) {
	mem := remotetest.NewMem(map[string]string{"/www/index.php": "x"})
	ctx, cancel := context.WithCancel(context.Background())
	var seen string
	err := OpcacheReset(ctx, mem, "/www", func(ctx context.Context, n, _ string) error {
		seen = n
		cancel()
		return ctx.Err()
	})
	if !errors.Is(err, context.Canceled) {
		t.Errorf("err %v", err)
	}
	if _, ok := mem.Get("/www/" + seen); ok || seen == "" {
		t.Errorf("script %q left on the server", seen)
	}
}
