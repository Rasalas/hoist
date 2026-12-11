//go:build integration

package cmd

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rasalas/hoist/internal/remote/testservers"
)

// hoist get against one server of each family: FTP over TLS and SFTP.
func TestLiveGet(t *testing.T) {
	for _, name := range []string{"ftps", "sftp"} {
		var s testservers.Server
		for _, srv := range testservers.All {
			if srv.Name == name {
				s = srv
			}
		}
		t.Run(name, func(t *testing.T) {
			dir, root := liveProject(t, s)
			h := "--trust-host-key"
			if out, errOut, code := run(t, dir, "push", "--yes", h, "--all"); code != 0 {
				t.Fatalf("--all: %d\n%s\n%s", code, out, errOut)
			}
			srv := liveClient(t, s, root)
			ctx := context.Background()
			if err := srv.MkdirAll(ctx, root+"/media/2026 photos"); err != nil {
				t.Fatal(err)
			}
			for p, body := range map[string]string{"index.php": "hot fix", "media/2026 photos/a.txt": "a", "media/.htaccess": "Deny from all"} {
				if err := srv.Upload(ctx, strings.NewReader(body), root+"/"+p); err != nil {
					t.Fatal(err)
				}
			}
			out, errOut, code := run(t, dir, "get", "index.php", "media", "--yes", h)
			if code != 0 {
				t.Fatalf("get: %d\n%s\n%s", code, out, errOut)
			}
			for p, want := range map[string]string{"index.php": "hot fix", "media/2026 photos/a.txt": "a", "media/.htaccess": "Deny from all"} {
				if b, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(p))); err != nil || string(b) != want {
					t.Errorf("%s = %q, %v", p, b, err)
				}
			}
			// The server's index.php differs from the deployed commit: the next push expects it.
			git(t, dir, "add", "-A")
			git(t, dir, "commit", "-qm", "take the server's files")
			if out, errOut, code := run(t, dir, "push", "--yes", h); code != 0 {
				t.Fatalf("push after get: %d\n%s\n%s", code, out, errOut)
			}
		})
	}
}
