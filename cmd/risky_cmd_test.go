package cmd

import (
	"encoding/json"
	"strings"
	"testing"
)

// riskyProject commits a database dump next to the usual change.
func riskyProject(t *testing.T, env string) string {
	t.Helper()
	dir := project(t, env)
	write(t, dir, "dump.sql", "DROP TABLE users;")
	git(t, dir, "add", "dump.sql")
	git(t, dir, "commit", "-qm", "dump")
	return dir
}

type riskyDoc struct {
	Result  string `json:"result"`
	Uploads []struct {
		Path  string `json:"path"`
		Risky string `json:"risky"`
	} `json:"uploads"`
	LeftOut       []string `json:"risky_left_out"`
	MarkerWritten bool     `json:"marker_written"`
}

func TestRiskyFileIsLeftOutOnLiveWithoutOptIn(t *testing.T) {
	t.Parallel()
	dir := riskyProject(t, "")
	mem := fakeServer(t, atBase())
	id := savePlan(t, dir, "--delete")
	out, errOut, code := run(t, dir, "push", "--apply", id, "--json")
	if code != 0 {
		t.Fatalf("code %d\n%s\n%s", code, out, errOut)
	}
	var doc riskyDoc
	if err := json.Unmarshal([]byte(out), &doc); err != nil {
		t.Fatal(err)
	}
	if _, ok := mem.Get("/www/dump.sql"); ok {
		t.Error("dump.sql was uploaded")
	}
	if mustGet(t, mem, "/www/index.php") != "v2" || len(doc.LeftOut) != 1 || doc.LeftOut[0] != "dump.sql" {
		t.Errorf("left out %v\n%s", doc.LeftOut, out)
	}
	if !doc.MarkerWritten {
		t.Error("leaving a risky file out made the deploy partial")
	}
	found := false
	for _, u := range doc.Uploads {
		found = found || u.Path == "dump.sql" && u.Risky == "*.sql"
	}
	if !found {
		t.Errorf("uploads %+v", doc.Uploads)
	}
}

func TestAllowRiskyUploadsThemOnLive(t *testing.T) {
	t.Parallel()
	dir := riskyProject(t, "")
	mem := fakeServer(t, atBase())
	id := savePlan(t, dir, "--allow-risky")
	out, errOut, code := run(t, dir, "push", "--apply", id)
	if code != 0 {
		t.Fatalf("code %d\n%s\n%s", code, out, errOut)
	}
	if got := mustGet(t, mem, "/www/dump.sql"); got != "DROP TABLE users;" {
		t.Errorf("dump.sql = %q", got)
	}
}

func TestRiskyFileIsOnlyMarkedOnStaging(t *testing.T) {
	t.Parallel()
	dir := riskyProject(t, "staging")
	mem := fakeServer(t, atBase())
	out, errOut, code := run(t, dir, "push", "--yes")
	if code != 0 || !strings.Contains(out, "risky: matches *.sql") || !strings.Contains(out, "1 risky file: they rarely belong") {
		t.Fatalf("code %d\n%s\n%s", code, out, errOut)
	}
	mustGet(t, mem, "/www/dump.sql")
}

func TestRiskyNoteOnLiveStatus(t *testing.T) {
	t.Parallel()
	dir := riskyProject(t, "")
	out, errOut, code := run(t, dir, "status")
	if code != 0 || !strings.Contains(out, "left out on LIVE") {
		t.Fatalf("code %d\n%s\n%s", code, out, errOut)
	}
}
