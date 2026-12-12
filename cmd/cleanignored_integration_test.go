//go:build integration

package cmd

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"strings"
	"testing"

	"github.com/rasalas/hoist/internal/remote/testservers"
)

// Every server: verify finds the internal files an earlier push left, a
// saved plan removes exactly those on a LIVE target, and rollback brings
// them back byte for byte.
func TestLiveCleanIgnored(t *testing.T) {
	testservers.Each(t, func(t *testing.T, s testservers.Server) {
		ctx := context.Background()
		dir, root := liveProject(t, s)
		git(t, dir, "config", "core.autocrlf", "false")
		files := map[string]string{"docs/setup.md": "# Setup\n", "docs/.drafts/a b.md": "draft\r\nmixed\n", "docs/net plan/map.bin": "\x00\x01\r\n\xff",
			"docker/app.yml": "services:\n", "Dockerfile": "FROM php:8.3\n"}
		for p, body := range files {
			write(t, dir, p, body)
		}
		git(t, dir, "add", "-A", "docs", "docker", "Dockerfile")
		git(t, dir, "commit", "-qm", "docs and docker")
		h := "--trust-host-key"
		hoist := func(want int, args ...string) string {
			t.Helper()
			out, errOut, code := run(t, dir, append(args, h)...)
			if code != want {
				t.Fatalf("%v: code %d, want %d\n%s\n%s", args, code, want, out, errOut)
			}
			return out
		}
		hoist(0, "push", "--yes", "--all")
		srv := liveClient(t, s, root)
		put := func(rel, content string) {
			t.Helper()
			if err := srv.Upload(ctx, strings.NewReader(content), root+"/"+rel); err != nil {
				t.Fatal(err)
			}
		}
		there := func(rel string) bool {
			t.Helper()
			_, err := srv.Stat(ctx, root+"/"+rel)
			if err != nil && !errors.Is(err, fs.ErrNotExist) {
				t.Fatal(err)
			}
			return err == nil
		}
		put(".env", "APP_KEY=x\n")
		put("docs/notes.txt", "from the customer\n")
		marker := srv.get(t, ".hoist/deployed.json")

		cfg := strings.Replace(readLocal(t, dir, ".hoist/config.toml"), "env = \"staging\"\n", "", 1)
		write(t, dir, ".hoist/config.toml", cfg+"ignore = [\"/docs/\", \"/docker/\", \"/Dockerfile\", \"/.env\"]\n")
		if out := hoist(0, "verify", "--extra"); !strings.Contains(out, "5 ignored files from git still there") || strings.Contains(out, ".env") || strings.Contains(out, "notes.txt") {
			t.Errorf("verify --extra:\n%s", out)
		}
		hoist(2, "clean", "--ignored", "--yes")

		var v struct{ Plan struct{ ID string } }
		if out := hoist(0, "clean", "--ignored", "--plan", "--json"); json.Unmarshal([]byte(out), &v) != nil || v.Plan.ID == "" {
			t.Fatalf("plan:\n%s", out)
		}
		put("docker/app.yml", "services: edited\n")
		hoist(3, "clean", "--apply", v.Plan.ID)
		hoist(3, "clean", "--ignored", "--plan")
		put("docker/app.yml", files["docker/app.yml"])
		if out := hoist(0, "clean", "--apply", v.Plan.ID); !strings.Contains(out, "5 deleted") || !strings.Contains(out, "3 empty folders removed") {
			t.Errorf("apply:\n%s", out)
		}
		for p := range files {
			if there(p) {
				t.Errorf("%s is still there", p)
			}
		}
		for _, d := range []string{"docker", "docs/.drafts", "docs/net plan"} {
			if there(d) {
				t.Errorf("the empty folder %s is still there", d)
			}
		}
		for _, p := range []string{".env", "docs/notes.txt", "index.php"} {
			if !there(p) {
				t.Errorf("%s is gone", p)
			}
		}
		if got := srv.get(t, ".hoist/deployed.json"); got != marker {
			t.Errorf("the marker changed:\n%s", got)
		}
		hoist(0, "verify", "--extra")

		v.Plan.ID = ""
		if out := hoist(0, "rollback", "--plan", "--json"); json.Unmarshal([]byte(out), &v) != nil || v.Plan.ID == "" {
			t.Fatalf("rollback plan:\n%s", out)
		}
		hoist(0, "rollback", "--apply", v.Plan.ID)
		for p, want := range files {
			if got := srv.get(t, p); got != want {
				t.Errorf("%s after the rollback: %q, want %q", p, got, want)
			}
		}
		if got := srv.get(t, ".hoist/deployed.json"); got != marker {
			t.Errorf("the marker after the rollback:\n%s", got)
		}
		if out := hoist(0, "status"); !strings.Contains(out, "Nothing to hoist") {
			t.Errorf("status:\n%s", out)
		}
	})
}

// Releases: the next push leaves the files out, and clean --ignored says so.
func TestCleanIgnoredOnAReleaseTarget(t *testing.T) {
	root := testservers.Root(t)
	dir := releaseProject(t, root, "")
	write(t, dir, ".hoist/config.toml", strings.Replace(readLocal(t, dir, ".hoist/config.toml"), "\".env\", ", "", 1))
	commitChange(t, dir, "docs/setup.md", "# Setup\n")
	hoist := func(want int, args ...string) string {
		t.Helper()
		out, errOut, code := run(t, dir, append(args, "--trust-host-key")...)
		if code != want {
			t.Fatalf("%v: code %d, want %d\n%s\n%s", args, code, want, out, errOut)
		}
		return out + errOut
	}
	hoist(0, "push", "--yes")
	write(t, dir, ".hoist/config.toml", readLocal(t, dir, ".hoist/config.toml")+"ignore = [\"/docs/\"]\n")
	if out := hoist(2, "clean", "--ignored"); !strings.Contains(out, "docs/setup.md") || !strings.Contains(out, "the next hoist push builds a release without them") {
		t.Errorf("live release:\n%s", out)
	}
	commitChange(t, dir, "index.php", "v2")
	hoist(0, "push", "--yes")
	if out := hoist(0, "verify", "--extra"); strings.Contains(out, "ignored") {
		t.Errorf("after the push:\n%s", out)
	}
	if out := hoist(0, "clean", "--ignored"); !strings.Contains(out, "1 older release still holds") {
		t.Errorf("old release:\n%s", out)
	}
}
