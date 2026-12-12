package cmd

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rasalas/hoist/internal/app"
	"github.com/rasalas/hoist/internal/remote/remotetest"
)

const (
	pullOurs   = "local\nb\nc\nd\ne\n"
	pullTheirs = "server\nb\nc\nd\ne\n"
)

// pullConflicted leaves index.php with the markers of hoist pull.
func pullConflicted(t *testing.T) (string, *remotetest.Mem) {
	t.Helper()
	dir, mem := pulledProject(t)
	mem.Put("/www/index.php", pullTheirs)
	write(t, dir, "index.php", pullOurs)
	out, errOut, code := run(t, dir, "pull")
	if code != exitDrift || !strings.Contains(readLocal(t, dir, "index.php"), "<<<<<<< local") {
		t.Fatalf("code %d\n%s\n%s", code, out, errOut)
	}
	for _, want := range []string{"or take the server's version: hoist pull --theirs index.php", "or keep yours: hoist pull --ours index.php"} {
		if !strings.Contains(out, want) {
			t.Errorf("the card lacks %q:\n%s", want, out)
		}
	}
	return dir, mem
}

// What the conflict card advises works, with and without paths.
func TestPullTakesOneSideAfterAConflict(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		args []string
		want string
		note string
	}{
		{[]string{"--theirs"}, pullTheirs, "took the server's version  index.php"},
		{[]string{"--theirs", "index.php"}, pullTheirs, "took the server's version  index.php"},
		{[]string{"--ours"}, pullOurs, "put back your version from before the conflict  index.php"},
		{[]string{"--ours", "index.php"}, pullOurs, "put back your version from before the conflict  index.php"},
	} {
		t.Run(strings.Join(tc.args, " "), func(t *testing.T) {
			t.Parallel()
			dir, mem := pullConflicted(t)
			marked := readLocal(t, dir, "index.php")
			out, errOut, code := run(t, dir, append([]string{"pull"}, tc.args...)...)
			if code != 0 || !strings.Contains(out, tc.note) || strings.Contains(out, "you edited") {
				t.Fatalf("code %d\n%s\n%s", code, out, errOut)
			}
			if got := readLocal(t, dir, "index.php"); got != tc.want {
				t.Errorf("index.php = %q", got)
			}
			kept := false
			files, _ := filepath.Glob(filepath.Join(dir, ".hoist/pulls/*/files/index.php"))
			for _, f := range files {
				b, _ := os.ReadFile(f)
				kept = kept || string(b) == marked
			}
			if len(files) != 2 || !kept {
				t.Errorf("no backup of the replaced file in %v", files)
			}
			if out, errOut, code := run(t, dir, "push", "--yes"); code != 0 {
				t.Fatalf("push: code %d\n%s\n%s", code, out, errOut)
			}
			if got := mustGet(t, mem, "/www/index.php"); got != tc.want {
				t.Errorf("server = %q", got)
			}
		})
	}
}

// Work done in the file since is kept and named.
func TestPullOneSideKeepsEditsMadeAfterTheConflict(t *testing.T) {
	t.Parallel()
	for _, side := range []string{"--theirs", "--ours"} {
		t.Run(side, func(t *testing.T) {
			t.Parallel()
			dir, _ := pullConflicted(t)
			edited := readLocal(t, dir, "index.php") + "an hour of work\n"
			write(t, dir, "index.php", edited)
			out, errOut, code := run(t, dir, "pull", side, "--json")
			var doc struct {
				Files []struct {
					Path, Status, Backup string
					Edited               bool
				}
			}
			if err := json.Unmarshal([]byte(out), &doc); err != nil || code != 0 || len(doc.Files) != 1 {
				t.Fatalf("code %d %v\n%s\n%s", code, err, out, errOut)
			}
			f := doc.Files[0]
			if !f.Edited || f.Status != strings.TrimPrefix(side, "--") || f.Backup == "" || readLocal(t, dir, f.Backup) != edited {
				t.Errorf("%+v", f)
			}
			if got, want := readLocal(t, dir, "index.php"), map[string]string{"--theirs": pullTheirs, "--ours": pullOurs}[side]; got != want {
				t.Errorf("index.php = %q", got)
			}
		})
	}
	t.Run("message", func(t *testing.T) {
		t.Parallel()
		dir, _ := pullConflicted(t)
		write(t, dir, "index.php", readLocal(t, dir, "index.php")+"more\n")
		if out, _, code := run(t, dir, "pull", "--ours"); code != 0 || !strings.Contains(out, "you edited index.php after the conflict; that version is in .hoist/pulls/") {
			t.Errorf("code %d\n%s", code, out)
		}
	})
}

// A plain pull says what is left to do and writes nothing.
func TestPullOfAnUnresolvedFileSaysSo(t *testing.T) {
	t.Parallel()
	for _, server := range []string{pullTheirs, "someone else\nb\nc\nd\ne\n"} {
		dir, mem := pullConflicted(t)
		mem.Put("/www/index.php", server)
		marked := readLocal(t, dir, "index.php")
		for _, args := range [][]string{{"pull"}, {"pull", "index.php"}} {
			out, errOut, code := run(t, dir, args...)
			if code != exitDrift || !strings.Contains(out, "still has conflict markers, line 1") || strings.Contains(out, "Nothing to pull") ||
				!strings.Contains(out, "hoist pull --theirs index.php") {
				t.Errorf("%v: code %d\n%s\n%s", args, code, out, errOut)
			}
			if got := readLocal(t, dir, "index.php"); got != marked {
				t.Errorf("%v wrote %q", args, got)
			}
		}
		// --theirs takes what the server has now.
		if out, _, code := run(t, dir, "pull", "--theirs"); code != 0 || readLocal(t, dir, "index.php") != server {
			t.Errorf("--theirs: code %d\n%s", code, out)
		}
	}
}

// Once resolved by hand the file is pushed; --theirs does not take it back.
func TestResolvedFileIsPushed(t *testing.T) {
	t.Parallel()
	dir, mem := pullConflicted(t)
	out, errOut, code := run(t, dir, "push", "--yes")
	if code != exitUsage || !strings.Contains(out, "index.php  line 1") || !strings.Contains(out, "or keep yours: hoist pull --ours index.php") ||
		strings.Contains(out, "merged with the server") {
		t.Fatalf("push with markers: code %d\n%s\n%s", code, out, errOut)
	}
	const resolved = "both\nb\nc\nd\ne\n"
	write(t, dir, "index.php", resolved)
	if out, _, code := run(t, dir, "pull", "--theirs"); code != 0 || readLocal(t, dir, "index.php") != resolved {
		t.Errorf("pull --theirs: code %d\n%s", code, out)
	}
	out, errOut, code = run(t, dir, "push", "--yes")
	if code != 0 || !strings.Contains(out, "merged with the server") {
		t.Fatalf("push: code %d\n%s\n%s", code, out, errOut)
	}
	if got := mustGet(t, mem, "/www/index.php"); got != resolved {
		t.Errorf("server = %q", got)
	}
}

// --theirs and --ours settle the file that is open, not the ones pull merged.
func TestPullOneSideLeavesMergedFilesAlone(t *testing.T) {
	t.Parallel()
	dir := project(t, "staging")
	commitChange(t, dir, "index.php", pullBase)
	commitChange(t, dir, "coupons.php", pullBase)
	mem := fakeServer(t, atBase())
	if out, errOut, code := run(t, dir, "push", "--yes"); code != 0 {
		t.Fatalf("code %d\n%s\n%s", code, out, errOut)
	}
	mem.Put("/www/index.php", pullTheirs)
	mem.Put("/www/coupons.php", pullTheirs)
	write(t, dir, "index.php", pullOurs)
	write(t, dir, "coupons.php", "a\nb\nc\nd\nE\n")
	if out, _, code := run(t, dir, "pull"); code != exitDrift {
		t.Fatalf("code %d\n%s", code, out)
	}
	if out, _, code := run(t, dir, "pull", "--theirs"); code != 0 {
		t.Fatalf("code %d\n%s", code, out)
	}
	if got := readLocal(t, dir, "index.php"); got != pullTheirs {
		t.Errorf("index.php = %q", got)
	}
	if got := readLocal(t, dir, "coupons.php"); got != "server\nb\nc\nd\nE\n" {
		t.Errorf("the merge was replaced: %q", got)
	}
}

// After --ours the push replaces the server's change and does not call it merged.
func TestPushAfterOursNamesTheReplacedChange(t *testing.T) {
	t.Parallel()
	dir, mem := pullConflicted(t)
	if out, _, code := run(t, dir, "pull", "--ours"); code != 0 || !strings.Contains(out, "Put back your version of 1 file") {
		t.Fatalf("code %d\n%s", code, out)
	}
	out, errOut, code := run(t, dir, "push", "--yes")
	if code != 0 || !strings.Contains(out, "(replaces the server's change)") || strings.Contains(out, "merged with the server") {
		t.Fatalf("push: code %d\n%s\n%s", code, out, errOut)
	}
	if got := mustGet(t, mem, "/www/index.php"); got != pullOurs {
		t.Errorf("server = %q", got)
	}
}

// Without the kept copy --ours cannot know the earlier version.
func TestPullOursWithoutTheKeptCopy(t *testing.T) {
	t.Parallel()
	dir, _ := pullConflicted(t)
	marked := readLocal(t, dir, "index.php")
	files, _ := filepath.Glob(filepath.Join(dir, ".hoist/pulls/*/files/index.php"))
	if len(files) != 1 {
		t.Fatal(files)
	}
	if err := os.Remove(files[0]); err != nil {
		t.Fatal(err)
	}
	out, _, code := run(t, dir, "pull", "--ours")
	if code != exitDrift || !strings.Contains(out, "the version from before the pull is gone (.hoist/pulls/") || readLocal(t, dir, "index.php") != marked {
		t.Errorf("code %d\n%s", code, out)
	}
}

// A conflicted file that was deleted since comes back from either side.
func TestPullOneSideOfADeletedFile(t *testing.T) {
	t.Parallel()
	for side, want := range map[string]string{"--theirs": pullTheirs, "--ours": pullOurs} {
		dir, _ := pullConflicted(t)
		if err := os.Remove(filepath.Join(dir, "index.php")); err != nil {
			t.Fatal(err)
		}
		out, errOut, code := run(t, dir, "pull", side, "index.php")
		if code != 0 || readLocal(t, dir, "index.php") != want {
			t.Errorf("%s: code %d\n%s\n%s", side, code, out, errOut)
		}
	}
}

// A push without the unresolved file keeps the way out open.
func TestPushOfOtherFilesKeepsTheConflict(t *testing.T) {
	t.Parallel()
	dir, _ := pullConflicted(t)
	write(t, dir, "coupons.php", "x")
	if out, errOut, code := run(t, dir, "push", "--yes", "coupons.php"); code != 0 {
		t.Fatalf("code %d\n%s\n%s", code, out, errOut)
	}
	if out, _, code := run(t, dir, "pull", "--ours"); code != 0 || readLocal(t, dir, "index.php") != pullOurs {
		t.Errorf("code %d\n%s", code, out)
	}
}

// hoist status names the file also when the range does not have it, and a
// committed one in its row.
func TestStatusNamesUnresolvedFiles(t *testing.T) {
	t.Parallel()
	dir, _ := pullConflicted(t)
	out, errOut, code := run(t, dir, "status")
	if code != 0 || !strings.Contains(out, "hoist pull left conflict markers in index.php, line 1") {
		t.Fatalf("code %d\n%s\n%s", code, out, errOut)
	}
	commitChange(t, dir, "coupons.php", conflicted)
	out, _, code = run(t, dir, "status", "--json")
	var doc struct {
		Conflicts []struct {
			Path string
			Line int
		}
	}
	if err := json.Unmarshal([]byte(out), &doc); err != nil || code != 0 || len(doc.Conflicts) != 2 ||
		doc.Conflicts[0].Path != "coupons.php" || doc.Conflicts[0].Line != 2 || doc.Conflicts[1].Path != "index.php" || doc.Conflicts[1].Line != 1 {
		t.Errorf("code %d %v\n%s", code, err, out)
	}
	out, _, _ = run(t, dir, "status")
	if !strings.Contains(out, "unresolved conflict markers, line 2") || !strings.Contains(out, "1 file has unresolved conflict markers: a push stops until it is resolved") {
		t.Errorf("status:\n%s", out)
	}
	write(t, dir, "index.php", "both\n")
	if out, _, _ = run(t, dir, "status"); strings.Contains(out, "hoist pull left") {
		t.Errorf("a resolved file is still named:\n%s", out)
	}
}

// Deselected in the review, a file that only the pulled record names does not
// hold the marker back; the next push stops at it again.
func TestReviewWithoutThePulledConflict(t *testing.T) {
	t.Parallel()
	dir, mem := pullConflicted(t)
	before := marker(t, mem).Commit
	commitChange(t, dir, "coupons.php", "x")
	var seen app.Review
	out, err := reviewWith(t, dir, func(ix app.Interactor) app.Interactor { return selector{ix, &seen} }, app.PushOptions{})
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if got := mustGet(t, mem, "/www/index.php"); got != pullTheirs {
		t.Errorf("index.php = %q", got)
	}
	if marker(t, mem).Commit == before {
		t.Error("the marker did not move")
	}
	out, errOut, code := run(t, dir, "push", "--yes")
	if code != exitUsage || !strings.Contains(out, "index.php  line 1") {
		t.Errorf("code %d\n%s\n%s", code, out, errOut)
	}
}
