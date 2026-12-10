//go:build integration

// End-to-end runs of the hoist commands against the Docker servers.
// Run: go test -tags integration -p 1 ./...
package cmd

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rasalas/hoist/internal/remote"
	"github.com/rasalas/hoist/internal/remote/remotetest"
	"github.com/rasalas/hoist/internal/remote/testservers"
	"github.com/rasalas/hoist/internal/snapshot"
)

func TestMain(m *testing.M) { testservers.Main(m) }

func liveProject(t *testing.T, s testservers.Server) (dir, root string) {
	t.Helper()
	dir, root = t.TempDir(), testservers.Root(t)
	git(t, dir, "init", "-q", "-b", "main")
	write(t, dir, "index.php", "v1")
	write(t, dir, "old.php", "x")
	write(t, dir, ".gitignore", "/vendor/\n")
	git(t, dir, "add", "-A")
	git(t, dir, "commit", "-qm", "base")
	cfg := fmt.Sprintf("[targets.it]\nprotocol = %q\nhost = \"localhost\"\nport = %d\nuser = %q\nremote_root = %q\npassword = \"env:HOIST_IT_PASSWORD\"\nenv = \"staging\"\ninclude = [\"/vendor/\"]\n",
		s.Protocol, s.Port, testservers.User, root)
	if s.Protocol == "ftps" {
		cfg += "tls_verify = false\n"
	}
	if s.Protocol == "ssh" {
		cfg += "strategy = \"filephase\"\n"
	}
	write(t, dir, ".hoist/config.toml", cfg)
	setenv(t, "HOIST_IT_PASSWORD", testservers.Password)
	return dir, root
}

func TestLiveCommands(t *testing.T) {
	testservers.Each(t, func(t *testing.T, s testservers.Server) {
		dir, root := liveProject(t, s)
		h := "--trust-host-key"
		expect := func(code, want int, out, errOut string) {
			t.Helper()
			if code != want {
				t.Fatalf("exit %d, want %d\nstdout:\n%s\nstderr:\n%s", code, want, out, errOut)
			}
		}

		// First deploy: no marker yet, so --since remote stops; --all uploads everything.
		out, errOut, code := run(t, dir, "push", "--yes", h, "--since", "remote")
		expect(code, exitUsage, out, errOut)
		if !strings.Contains(errOut, "no deploy marker") {
			t.Errorf("stderr: %s", errOut)
		}
		out, errOut, code = run(t, dir, "push", "--yes", h, "--all")
		expect(code, 0, out, errOut)

		// The marker is now the base: nothing to do.
		out, errOut, code = run(t, dir, "status", h)
		expect(code, 0, out, errOut)
		if !strings.Contains(out, "deployed ") || !strings.Contains(out, "Nothing to hoist") {
			t.Errorf("status:\n%s", out)
		}

		// A change with a delete and an include-only file, pushed as JSON: the
		// range push compares include files and records the manifest (ADR 029).
		write(t, dir, "index.php", "v2")
		write(t, dir, "vendor/lib.php", "lib")
		git(t, dir, "rm", "-q", "old.php")
		git(t, dir, "commit", "-qam", "change")
		out, errOut, code = run(t, dir, "push", "--yes", h, "--delete", "--json", "--since", "remote")
		expect(code, 0, out, errOut)
		var doc struct {
			Result    string `json:"result"`
			MarkerSet bool   `json:"marker_written"`
			Files     []struct{ Path, Status string }
		}
		if err := json.Unmarshal([]byte(out), &doc); err != nil || doc.Result != "complete" || !doc.MarkerSet || len(doc.Files) != 3 {
			t.Fatalf("json: %v\n%s", err, out)
		}

		// The manifest now covers vendor/: the next push skips it unlisted.
		out, errOut, code = run(t, dir, "push", "--yes", h)
		expect(code, 0, out, errOut)
		if !strings.Contains(out, "Nothing to hoist") || !strings.Contains(out, "1 include file unchanged since hoist uploaded") {
			t.Errorf("second push:\n%s", out)
		}
		write(t, dir, "vendor/extra.php", "extra")
		out, errOut, code = run(t, dir, "push", "--yes", h, "vendor/extra.php")
		expect(code, 0, out, errOut)
		out, errOut, code = run(t, dir, "verify", h, "--extra")
		expect(code, 0, out, errOut)
		if !strings.Contains(errOut+out, "All 4 files match") {
			t.Errorf("verify:\n%s\n%s", out, errOut)
		}

		// Someone edits the server: verify and push notice.
		edit := liveClient(t, s, root)
		if err := edit.Upload(context.Background(), strings.NewReader("hotfix"), edit.root+"/index.php"); err != nil {
			t.Fatal(err)
		}
		out, errOut, code = run(t, dir, "verify", h)
		expect(code, exitDrift, out, errOut)
		write(t, dir, "index.php", "v3")
		git(t, dir, "commit", "-qam", "v3")
		out, errOut, code = run(t, dir, "push", "--yes", h)
		expect(code, exitDrift, out, errOut)
		if !strings.Contains(out+errOut, "index.php") {
			t.Errorf("drift report:\n%s\n%s", out, errOut)
		}
		if err := edit.Upload(context.Background(), strings.NewReader("v2"), edit.root+"/index.php"); err != nil {
			t.Fatal(err)
		}
		out, errOut, code = run(t, dir, "push", "--yes", h)
		expect(code, 0, out, errOut)

		// Roll back the v3 push, then the include push is next in line.
		out, errOut, code = run(t, dir, "rollback", "--yes", h)
		expect(code, 0, out, errOut)
		if got := edit.get(t, "index.php"); got != "v2" {
			t.Errorf("after rollback index.php = %q", got)
		}
		out, errOut, code = run(t, dir, "rollback", "--list")
		expect(code, 0, out, errOut)
		if strings.Count(out, "\n") != 6 || strings.Count(out, " - ") != 1 { // header, 4 pushes (one of explicit paths), 1 rollback
			t.Errorf("backups:\n%s", out)
		}
		out, errOut, code = run(t, dir, "clean", "--yes", h)
		expect(code, 0, out, errOut)
		if !strings.Contains(out, "No leftover temp files") {
			t.Errorf("clean:\n%s", out)
		}
	})
}

func TestLiveEdit(t *testing.T) {
	testservers.Each(t, func(t *testing.T, s testservers.Server) {
		dir, root := liveProject(t, s)
		h := "--trust-host-key"
		write(t, dir, "sub dir/.htaccess", "Deny from all\n")
		git(t, dir, "add", "-A")
		git(t, dir, "commit", "-qm", "htaccess")
		if out, errOut, code := run(t, dir, "push", "--yes", h, "--all"); code != 0 {
			t.Fatalf("push: %d\n%s\n%s", code, out, errOut)
		}
		other := liveClient(t, s, root)

		// Happy path; the file is tracked, so hoist offers to update the working tree.
		tmp := editEnv(t, `echo "Header set X-It 1" >> "$1"`, "n")
		out, errOut, code := run(t, dir, "--plain", "edit", "sub dir/.htaccess", "--yes", h)
		if code != 0 {
			t.Fatalf("edit: %d\n%s\n%s", code, out, errOut)
		}
		if got := other.get(t, "sub dir/.htaccess"); got != "Deny from all\nHeader set X-It 1\n" {
			t.Errorf("after edit: %q", got)
		}
		if l := leftovers(t, tmp); len(l) > 0 {
			t.Errorf("temp folders left: %v", l)
		}
		if out, errOut, code := run(t, dir, "rollback", "--yes", h); code != 0 {
			t.Fatalf("rollback: %d\n%s\n%s", code, out, errOut)
		}
		if got := other.get(t, "sub dir/.htaccess"); got != "Deny from all\n" {
			t.Errorf("after rollback: %q", got)
		}

		// Someone else saves the file while the editor is open.
		downloads := 0
		rt := testRuntime(t)
		old := rt.Dial
		rt.Dial = func(ctx context.Context, o remote.Options) (remote.Client, error) {
			c, err := remote.Dial(ctx, o)
			if err != nil {
				return nil, err
			}
			return &remotetest.Faults{Client: c, OnDownload: func(p string) error {
				if strings.HasSuffix(p, "/.htaccess") {
					if downloads++; downloads == 2 {
						return other.Upload(context.Background(), strings.NewReader("Deny from all\n# theirs\n"), p)
					}
				}
				return nil
			}}, nil
		}
		defer func() { rt.Dial = old }()
		tmp = editEnv(t, `echo mine >> "$1"`)
		out, errOut, code = run(t, dir, "--plain", "edit", "sub dir/.htaccess", "--yes", h)
		if code != exitDrift || !strings.Contains(out, "+# theirs") {
			t.Fatalf("drift: %d\n%s\n%s", code, out, errOut)
		}
		if got := other.get(t, "sub dir/.htaccess"); got != "Deny from all\n# theirs\n" {
			t.Errorf("their change was overwritten: %q", got)
		}
		kept := leftovers(t, tmp)
		if len(kept) != 1 {
			t.Fatalf("edited copy not kept: %v", kept)
		}
		if b, _ := os.ReadFile(filepath.Join(kept[0], ".htaccess")); string(b) != "Deny from all\nmine\n" {
			t.Errorf("kept copy %q", b)
		}
	})
}

func TestLiveBackupAndRestore(t *testing.T) {
	testservers.Each(t, func(t *testing.T, s testservers.Server) {
		dir, root := liveProject(t, s)
		h := "--trust-host-key"
		expect := func(code, want int, out, errOut string) {
			t.Helper()
			if code != want {
				t.Fatalf("exit %d, want %d\nstdout:\n%s\nstderr:\n%s", code, want, out, errOut)
			}
		}
		write(t, dir, ".htaccess", "Deny from all\n")
		write(t, dir, "sub dir/grüße ä.txt", "hallo")
		write(t, dir, "cache/x.html", "cached")
		git(t, dir, "add", "-A")
		git(t, dir, "commit", "-qm", "site")
		out, errOut, code := run(t, dir, "push", "--yes", h, "--all")
		expect(code, 0, out, errOut)

		out, errOut, code = run(t, dir, "backup", h, "--exclude", "/cache/")
		expect(code, 0, out, errOut)
		other := liveClient(t, s, root)
		if err := other.Upload(context.Background(), strings.NewReader("v1 changed"), root+"/index.php"); err != nil {
			t.Fatal(err)
		}
		out, errOut, code = run(t, dir, "backup", h, "--jobs", "3", "--exclude", "/cache/")
		expect(code, 0, out, errOut)
		store := snapshot.Store{Dir: filepath.Join(dir, ".hoist", "snapshots")}
		all, err := store.List("it")
		if err != nil || len(all) != 2 || !all[1].Complete {
			t.Fatalf("snapshots %+v, %v", all, err)
		}
		first, second := all[0], all[1]
		want := map[string]bool{"index.php": true, "old.php": true, ".gitignore": true, ".htaccess": true, "sub dir/grüße ä.txt": true}
		if len(second.Files) != len(want) {
			t.Errorf("files %+v", second.Files)
		}
		for _, f := range second.Files {
			if !want[f.Path] {
				t.Errorf("unexpected %s", f.Path)
			}
		}
		for _, rel := range []string{".htaccess", "sub dir/grüße ä.txt"} {
			a, _ := os.Stat(snapshot.FilePath(store.Path(first.ID), rel))
			b, _ := os.Stat(snapshot.FilePath(store.Path(second.ID), rel))
			if a == nil || b == nil || !os.SameFile(a, b) {
				t.Errorf("%s should be hard-linked between snapshots", rel)
			}
		}
		if b, _ := os.ReadFile(snapshot.FilePath(store.Path(second.ID), "index.php")); string(b) != "v1 changed" {
			t.Errorf("second snapshot index.php = %q", b)
		}

		// Break the site, then restore the first snapshot without and with --delete.
		for p, c := range map[string]string{"index.php": "broken", "sub dir/grüße ä.txt": "kaputt", "shell.php": "evil"} {
			if err := other.Upload(context.Background(), strings.NewReader(c), root+"/"+p); err != nil {
				t.Fatal(err)
			}
		}
		if err := other.Remove(context.Background(), root+"/.htaccess"); err != nil {
			t.Fatal(err)
		}
		out, errOut, code = run(t, dir, "restore", first.ID, "--yes", h)
		expect(code, 0, out, errOut)
		for p, c := range map[string]string{"index.php": "v1", "sub dir/grüße ä.txt": "hallo", ".htaccess": "Deny from all\n", "shell.php": "evil", "cache/x.html": "cached"} {
			if got := other.get(t, p); got != c {
				t.Errorf("after restore %s = %q, want %q", p, got, c)
			}
		}
		out, errOut, code = run(t, dir, "restore", first.ID, "--yes", "--delete", h)
		expect(code, 0, out, errOut)
		if _, err := other.Stat(context.Background(), root+"/shell.php"); err == nil {
			t.Error("--delete should remove shell.php")
		}
		if got := other.get(t, "cache/x.html"); got != "cached" {
			t.Error("excluded cache must survive --delete")
		}

		// Both restores can be undone, newest first.
		out, errOut, code = run(t, dir, "rollback", "--yes", h)
		expect(code, 0, out, errOut)
		if got := other.get(t, "shell.php"); got != "evil" {
			t.Errorf("rollback of restore --delete: shell.php = %q", got)
		}
		out, errOut, code = run(t, dir, "rollback", "--yes", h)
		expect(code, 0, out, errOut)
		if got := other.get(t, "index.php"); got != "broken" {
			t.Errorf("rollback of restore: index.php = %q", got)
		}
	})
}

type liveConn struct {
	remote.Client
	root string
}

// Include deletes remove the folders they leave empty, but never one with
// a file hoist did not upload, hidden or not; rollback recreates them.
func TestLiveIncludeDeletesRemoveEmptiedFolders(t *testing.T) {
	testservers.Each(t, func(t *testing.T, s testservers.Server) {
		dir, root := liveProject(t, s)
		h := "--trust-host-key"
		for _, p := range []string{"vendor/acme/one/src/a.php", "vendor/acme/one/b.php", "vendor/acme/two/src/c.php", "vendor/acme/two/d.php"} {
			write(t, dir, p, p)
		}
		var doc struct {
			Result      string   `json:"result"`
			IncludesW   bool     `json:"includes_written"`
			RemovedDirs []string `json:"removed_dirs"`
			Warnings    []string `json:"warnings"`
		}
		out, errOut, code := run(t, dir, "push", "--yes", h, "--all", "--json")
		if err := json.Unmarshal([]byte(out), &doc); err != nil || code != 0 || !doc.IncludesW {
			t.Fatalf("--all: %d %v\n%s\n%s", code, err, out, errOut)
		}
		srv := liveClient(t, s, root)
		ctx := context.Background()
		if err := srv.Upload(ctx, strings.NewReader("theirs"), root+"/vendor/acme/one/src/.foreign"); err != nil {
			t.Fatal(err)
		}
		if err := os.RemoveAll(filepath.Join(dir, "vendor/acme")); err != nil {
			t.Fatal(err)
		}
		doc.RemovedDirs = nil
		out, errOut, code = run(t, dir, "push", "--yes", h, "--delete", "--json")
		if err := json.Unmarshal([]byte(out), &doc); err != nil || code != 0 || doc.Result != "complete" {
			t.Fatalf("delete: %d %v\n%s\n%s", code, err, out, errOut)
		}
		if strings.Join(doc.RemovedDirs, ",") != "vendor/acme/two/src,vendor/acme/two" || len(doc.Warnings) != 0 {
			t.Errorf("removed %v, warnings %v", doc.RemovedDirs, doc.Warnings)
		}
		if _, err := srv.Stat(ctx, root+"/vendor/acme/two"); err == nil {
			t.Error("vendor/acme/two should be gone")
		}
		if got := srv.get(t, "vendor/acme/one/src/.foreign"); got != "theirs" {
			t.Errorf(".foreign = %q", got)
		}
		out, errOut, code = run(t, dir, "rollback", "--yes", h)
		if code != 0 {
			t.Fatalf("rollback: %d\n%s\n%s", code, out, errOut)
		}
		if got := srv.get(t, "vendor/acme/two/src/c.php"); got != "vendor/acme/two/src/c.php" {
			t.Errorf("rollback: c.php = %q", got)
		}
	})
}

// Uncommitted uploads are recorded and the next push cleans up after them (ADR 036).
func TestLiveOverlay(t *testing.T) {
	testservers.Each(t, func(t *testing.T, s testservers.Server) {
		dir, root := liveProject(t, s)
		h := "--trust-host-key"
		if out, errOut, code := run(t, dir, "push", "--yes", h, "--all"); code != 0 {
			t.Fatalf("--all: %d\n%s\n%s", code, out, errOut)
		}
		write(t, dir, "index.php", "wip")
		write(t, dir, "probe.php", "probe")
		if out, errOut, code := run(t, dir, "push", "--yes", h, "-u"); code != 0 {
			t.Fatalf("-u: %d\n%s\n%s", code, out, errOut)
		}
		out, errOut, code := run(t, dir, "status", h)
		if code != 0 || !strings.Contains(out, "+ 2 uncommitted files: index.php, probe.php") {
			t.Fatalf("status: %d\n%s\n%s", code, out, errOut)
		}
		git(t, dir, "checkout", "index.php")
		out, errOut, code = run(t, dir, "push", "--yes", h, "--json")
		var doc struct {
			Result  string `json:"result"`
			Written struct {
				Overlay []string `json:"overlay"`
			} `json:"written_marker"`
		}
		if err := json.Unmarshal([]byte(out), &doc); err != nil || code != 0 || doc.Result != "complete" || strings.Join(doc.Written.Overlay, ",") != "probe.php" {
			t.Fatalf("push: %d %v\n%s\n%s", code, err, out, errOut)
		}
		srv := liveClient(t, s, root)
		if got := srv.get(t, "index.php"); got != "v1" {
			t.Errorf("index.php = %q, want the committed v1", got)
		}
		if got := srv.get(t, "probe.php"); got != "probe" {
			t.Errorf("probe.php = %q", got)
		}
	})
}

func liveClient(t *testing.T, s testservers.Server, root string) *liveConn {
	return &liveConn{Client: s.Dial(t, root), root: root}
}

func (c *liveConn) get(t *testing.T, rel string) string {
	t.Helper()
	var b strings.Builder
	if err := c.Download(context.Background(), c.root+"/"+rel, &b, 0); err != nil {
		t.Fatal(err)
	}
	return b.String()
}
