package cmd

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rasalas/hoist/internal/remote/remotetest"
	"github.com/rasalas/hoist/internal/task"
)

// massProject deploys index.php and lib/0.php … lib/<n-1>.php to a staging
// target, then commits the removal of the first del lib files.
func massProject(t *testing.T, n, del int, limits string) (string, *remotetest.Mem) {
	t.Helper()
	dir := t.TempDir()
	git(t, dir, "init", "-q", "-b", "main")
	server := map[string]string{"/www/index.php": "v1"}
	write(t, dir, "index.php", "v1")
	for i := range n {
		write(t, dir, fmt.Sprintf("lib/%d.php", i), "x")
		server[fmt.Sprintf("/www/lib/%d.php", i)] = "x"
	}
	git(t, dir, "add", "-A")
	git(t, dir, "commit", "-qm", "base")
	write(t, dir, ".hoist/config.toml", "[targets.web]\nprotocol = \"sftp\"\nhost = \"deploy.example.invalid\"\nuser = \"u\"\n"+
		"remote_root = \"/www\"\npassword = \"env:HOIST_TEST_NEVER_SET\"\nenv = \"staging\"\n"+limits)
	mem := fakeServer(t, server)
	if out, errOut, code := run(t, dir, "mark", "--yes"); code != 0 {
		t.Fatalf("mark: code %d\n%s\n%s", code, out, errOut)
	}
	for i := range del {
		if err := os.Remove(filepath.Join(dir, fmt.Sprintf("lib/%d.php", i))); err != nil {
			t.Fatal(err)
		}
	}
	git(t, dir, "commit", "-qam", "remove lib")
	return dir, mem
}

func libFiles(mem *remotetest.Mem) int {
	n := 0
	for _, p := range mem.Paths() {
		if strings.HasPrefix(p, "/www/lib/") {
			n++
		}
	}
	return n
}

func TestMassDeleteNeedsItsOwnFlag(t *testing.T) {
	t.Parallel()
	dir, mem := massProject(t, 60, 51, "")
	for _, args := range [][]string{{}, {"--force"}} {
		out, errOut, code := run(t, dir, append([]string{"push", "--yes", "--delete"}, args...)...)
		if code != exitUsage || !strings.Contains(errOut, "refusing to delete 51 files (83 % of 61) without an extra confirmation") ||
			!strings.Contains(errOut, "wrong branch or commit") || !strings.Contains(errOut, "--allow-mass-delete") || !strings.Contains(errOut, "lib/ 51") {
			t.Fatalf("%v: code %d\n%s\n%s", args, code, out, errOut)
		}
		if !strings.Contains(out, "51 deletes: 83 % of the 61 files, unusually many") {
			t.Errorf("%v: no warning on the plan card:\n%s", args, out)
		}
	}
	if n := libFiles(mem); n != 60 {
		t.Fatalf("the server changed: %d lib files", n)
	}
	// Without --delete nothing is deleted, so nothing needs the flag.
	if out, errOut, code := run(t, dir, "push", "--yes", "--json"); code != 0 || strings.Contains(out, "mass_delete") {
		t.Fatalf("unarmed: code %d\n%s\n%s", code, out, errOut)
	}
	out, errOut, code := run(t, dir, "push", "--yes", "--delete", "--allow-mass-delete", "--json")
	var doc struct {
		Result     string `json:"result"`
		MassDelete struct {
			Count   int    `json:"count"`
			Total   int    `json:"total"`
			Percent int    `json:"percent"`
			Folders string `json:"folders"`
			Allowed bool   `json:"allowed"`
		} `json:"mass_delete"`
	}
	if err := json.Unmarshal([]byte(out), &doc); code != 0 || err != nil {
		t.Fatalf("code %d %v\n%s\n%s", code, err, out, errOut)
	}
	if m := doc.MassDelete; m.Count != 51 || m.Total != 61 || m.Percent != 83 || m.Folders != "lib/ 51" || !m.Allowed {
		t.Errorf("mass_delete %+v", m)
	}
	if n := libFiles(mem); n != 9 {
		t.Errorf("%d lib files left", n)
	}
}

func TestMassDeleteLimits(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name     string
		n, del   int
		limits   string
		refused  bool
		contains string
	}{
		{"under both", 100, 12, "", false, ""},
		{"over the percentage", 40, 12, "", true, "12 files (29 % of 41)"},
		{"over max_deletes", 400, 51, "", true, "51 files (12 % of 401)"},
		{"own limits", 40, 12, "max_deletes = 5\nmax_deletes_percent = 0\n", true, "refusing to delete 12 files"},
		{"percent only", 400, 60, "max_deletes = 0\n", false, ""},
		{"both off", 20, 19, "max_deletes = 0\nmax_deletes_percent = 0\n", false, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			dir, mem := massProject(t, c.n, c.del, c.limits)
			out, errOut, code := run(t, dir, "push", "--yes", "--delete")
			if c.refused {
				if code != exitUsage || !strings.Contains(errOut, c.contains) || libFiles(mem) != c.n {
					t.Fatalf("code %d\n%s\n%s", code, out, errOut)
				}
				return
			}
			if code != 0 || libFiles(mem) != c.n-c.del {
				t.Fatalf("code %d\n%s\n%s", code, out, errOut)
			}
		})
	}
}

func TestMassDeleteInSavedPlans(t *testing.T) {
	t.Parallel()
	dir, mem := massProject(t, 60, 51, "")
	if out, errOut, code := run(t, dir, "push", "--plan", "--delete"); code != exitUsage || !strings.Contains(errOut, "refusing to delete 51 files") {
		t.Fatalf("--plan without the flag: code %d\n%s\n%s", code, out, errOut)
	}
	id := savePlan(t, dir, "--delete", "--allow-mass-delete")
	raw, err := os.ReadFile(filepath.Join(dir, ".hoist", "plans", id+".json"))
	if err != nil || !strings.Contains(string(raw), `"allow_mass_delete": true`) {
		t.Fatalf("plan %v\n%s", err, raw)
	}
	if out, errOut, code := run(t, dir, "push", "--apply", id); code != 0 || libFiles(mem) != 9 {
		t.Fatalf("apply: code %d\n%s\n%s", code, out, errOut)
	}
}

func TestMassDeleteOnLinePrompts(t *testing.T) {
	t.Parallel()
	dir, mem := massProject(t, 60, 51, "")
	rt := testRuntime(t)
	rt.StdinTTY = true
	var asked []string
	answers := []bool{false}
	rt.YesNo = func(q string, def bool) (bool, error) {
		asked = append(asked, q)
		a := answers[0]
		answers = answers[1:]
		return a, nil
	}
	if out, errOut, code := run(t, dir, "push", "--delete"); code != exitAbort || libFiles(mem) != 60 {
		t.Fatalf("declined: code %d\n%s\n%s", code, out, errOut)
	}
	if len(asked) != 1 || asked[0] != "Delete 51 files (83 % of 61)? That is unusually many" {
		t.Fatalf("asked %q", asked)
	}
	asked, answers = nil, []bool{true, true}
	if out, errOut, code := run(t, dir, "push", "--delete"); code != 0 || libFiles(mem) != 9 || len(asked) != 2 {
		t.Fatalf("confirmed: code %d asked %q\n%s\n%s", code, asked, out, errOut)
	}
}

func TestMassDeleteOnReleases(t *testing.T) {
	t.Parallel()
	dir := sshProject(t, "")
	for i := range 20 {
		write(t, dir, fmt.Sprintf("lib/%d.php", i), fmt.Sprintf("lib %d", i))
	}
	git(t, dir, "add", "-A")
	git(t, dir, "commit", "-qm", "lib")
	mem, _ := releaseServer(t, nil)
	if out, errOut, code := run(t, dir, "push", "--yes"); code != 0 {
		t.Fatalf("first push %d\n%s\n%s", code, out, errOut)
	}
	first := currentRelease(t, mem)

	// A move is no loss: the content is still in the release.
	git(t, dir, "mv", "lib", "src")
	git(t, dir, "commit", "-qm", "move")
	if out, errOut, code := run(t, dir, "push", "--yes"); code != 0 || currentRelease(t, mem) == first {
		t.Fatalf("move: code %d\n%s\n%s", code, out, errOut)
	}
	moved := currentRelease(t, mem)

	git(t, dir, "rm", "-rq", "src")
	git(t, dir, "commit", "-qm", "drop src")
	out, errOut, code := run(t, dir, "push", "--yes")
	if code != exitUsage || !strings.Contains(errOut, "refusing to delete 20 files (95 % of 21)") || currentRelease(t, mem) != moved {
		t.Fatalf("code %d\n%s\n%s", code, out, errOut)
	}
	if out, errOut, code := run(t, dir, "push", "--yes", "--allow-mass-delete"); code != 0 || currentRelease(t, mem) == moved {
		t.Fatalf("allowed: code %d\n%s\n%s", code, out, errOut)
	}
}

func TestMassDeleteIgnoresBuildOutput(t *testing.T) {
	t.Parallel()
	dir := sshProject(t, "[targets.web.build]\ntasks = [\"assets\"]\ninclude = [\"/dist/\"]\n[tasks.assets]\nrun = \"build\"\nwhere = \"local\"\n")
	write(t, dir, ".gitignore", "dist/\n")
	git(t, dir, "add", ".gitignore")
	git(t, dir, "commit", "-qm", "ignore dist")
	mem, _ := releaseServer(t, nil)
	testRuntime(t).RunLocal = func(_ context.Context, c task.LocalCommand) (int, error) {
		for i := range 60 {
			write(t, c.Dir, fmt.Sprintf("dist/%d.js", i), "built")
		}
		return 0, nil
	}
	for i, body := range []string{"", "v3"} {
		if body != "" {
			commitChange(t, dir, "index.php", body)
		}
		if out, errOut, code := run(t, dir, "push", "--yes"); code != 0 || mustGet(t, mem.Mem, "/www/current/dist/59.js") != "built" {
			t.Fatalf("push %d: code %d\n%s\n%s", i, code, out, errOut)
		}
	}
}
