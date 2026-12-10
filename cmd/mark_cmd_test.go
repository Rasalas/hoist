package cmd

import (
	"encoding/json"
	"os/exec"
	"strings"
	"testing"

	"github.com/rasalas/hoist/internal/meta"
	"github.com/rasalas/hoist/internal/remote/remotetest"
)

func revParse(t *testing.T, dir, rev string) string {
	t.Helper()
	out, err := exec.Command("git", "-C", dir, "rev-parse", rev).Output()
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(out))
}

func serverMarker(t *testing.T, mem *remotetest.Mem) *meta.Marker {
	t.Helper()
	raw, ok := mem.Get("/www/.hoist/deployed.json")
	if !ok {
		return nil
	}
	m, err := meta.ParseMarker([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func TestMarkWritesTheMarkerOnlyWhenTheServerMatches(t *testing.T) {
	t.Parallel()
	dir := project(t, "staging")
	head := revParse(t, dir, "HEAD")
	base := revParse(t, dir, "HEAD~1")
	mem := fakeServer(t, atBase())

	out, errOut, code := run(t, dir, "mark", "--yes")
	if code != exitDrift || serverMarker(t, mem) != nil {
		t.Fatalf("mismatch: code %d\n%s\n%s", code, out, errOut)
	}
	if !strings.Contains(out, "index.php") || !strings.Contains(out, "--force") {
		t.Errorf("mismatch output:\n%s\n%s", out, errOut)
	}

	// The server holds the base commit, so marking it succeeds.
	if out, errOut, code = run(t, dir, "mark", "--yes", "HEAD~1"); code != 0 {
		t.Fatalf("mark base: code %d\n%s\n%s", code, out, errOut)
	}
	if m := serverMarker(t, mem); m == nil || m.Commit != base || m.Mark != "verified" || m.Branch != "" {
		t.Fatalf("marker %+v", m)
	}

	out, errOut, code = run(t, dir, "mark", "--yes", "--force", "--json")
	if code != 0 {
		t.Fatalf("--force: code %d\n%s\n%s", code, out, errOut)
	}
	var doc struct {
		Result string                   `json:"result"`
		Commit string                   `json:"commit"`
		Verify *struct{ Result string } `json:"verify"`
		Marker *meta.Marker             `json:"written_marker"`
		Backup string                   `json:"backup"`
		Files  json.RawMessage          `json:"files"`
	}
	if err := json.Unmarshal([]byte(out), &doc); err != nil || doc.Result != "complete" || doc.Commit != head ||
		doc.Verify == nil || doc.Verify.Result != "mismatch" || doc.Marker == nil || doc.Marker.Mark != "forced" {
		t.Fatalf("json %+v %v\n%s", doc, err, out)
	}
	if m := serverMarker(t, mem); m.Commit != head || m.Branch != "main" || m.Backup != doc.Backup {
		t.Errorf("forced marker %+v", m)
	}
	if got := mustGet(t, mem, "/www/index.php"); got != "v1" {
		t.Errorf("mark uploaded a file: %q", got)
	}

	// Rolling the forced mark back restores the verified one.
	if out, errOut, code = run(t, dir, "rollback", "--yes"); code != 0 {
		t.Fatalf("rollback: code %d\n%s\n%s", code, out, errOut)
	}
	if m := serverMarker(t, mem); m == nil || m.Commit != base {
		t.Errorf("marker after rollback %+v", m)
	}
}

func TestMarkOnALiveTargetNeedsPlanAndApply(t *testing.T) {
	t.Parallel()
	dir := project(t, "")
	head := revParse(t, dir, "HEAD")
	mem := fakeServer(t, map[string]string{"/www/index.php": "v2"})
	if _, _, code := run(t, dir, "mark", "--yes"); code != exitUsage {
		t.Fatalf("--yes on LIVE: code %d", code)
	}
	planID := func() string {
		t.Helper()
		out, errOut, code := run(t, dir, "mark", "--plan", "--json")
		var doc struct {
			Plan struct{ ID string } `json:"plan"`
		}
		if err := json.Unmarshal([]byte(out), &doc); code != 0 || err != nil || doc.Plan.ID == "" {
			t.Fatalf("--plan: code %d %v\n%s\n%s", code, err, out, errOut)
		}
		return doc.Plan.ID
	}
	first, second := planID(), planID()
	if serverMarker(t, mem) != nil {
		t.Fatal("--plan wrote the marker")
	}
	if _, _, code := run(t, dir, "mark", "--apply", first, "--force"); code != exitUsage {
		t.Errorf("--force with --apply: code %d", code)
	}
	if out, errOut, code := run(t, dir, "mark", "--apply", first); code != 0 {
		t.Fatalf("--apply: code %d\n%s\n%s", code, out, errOut)
	}
	if m := serverMarker(t, mem); m == nil || m.Commit != head {
		t.Fatalf("marker %+v", m)
	}
	// The second plan was made before the first one wrote the marker.
	if out, errOut, code := run(t, dir, "mark", "--apply", second); code != exitDrift {
		t.Errorf("changed marker: code %d\n%s\n%s", code, out, errOut)
	}
}
