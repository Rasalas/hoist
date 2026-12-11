package cmd

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/rasalas/hoist/internal/remote/remotetest"
)

// site serves the fake server's remote root over HTTPS. hidden answers
// 403 for paths with that prefix; every request is recorded.
type site struct {
	mu     sync.Mutex
	paths  []string
	hidden []string
	routed []string // prefixes a front controller answers with a page
}

func (s *site) start(t *testing.T, dir string, mem *remotetest.Mem) *httptest.Server {
	t.Helper()
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		s.paths = append(s.paths, r.URL.Path)
		s.mu.Unlock()
		for _, h := range s.hidden {
			if strings.HasPrefix(r.URL.Path, h) {
				http.Error(w, "forbidden", http.StatusForbidden)
				return
			}
		}
		for _, p := range s.routed {
			if strings.HasPrefix(r.URL.Path, p) {
				_, _ = w.Write([]byte("<html>shop</html>"))
				return
			}
		}
		if body, ok := mem.Get("/www" + r.URL.Path); ok {
			_, _ = w.Write([]byte(body))
			return
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(srv.Close)
	testRuntime(t).HTTP = srv.Client()
	write(t, dir, ".hoist/config.toml", strings.Replace(readFile(t, dir, ".hoist/config.toml"), "[targets.web]\n", "[targets.web]\nurl = \""+srv.URL+"/\"\n", 1))
	return srv
}

type doctorDoc struct {
	Result   string `json:"result"`
	ExitCode int    `json:"exit_code"`
	Checks   []struct {
		Path   string `json:"path"`
		Status int    `json:"status"`
		Result string `json:"result"`
	} `json:"checks"`
}

func doctorJSON(t *testing.T, dir string) (doctorDoc, int, string) {
	t.Helper()
	out, errOut, code := run(t, dir, "doctor", "--json")
	var doc doctorDoc
	if err := json.Unmarshal([]byte(out), &doc); err != nil {
		t.Fatalf("%v\n%s\n%s", err, out, errOut)
	}
	return doc, code, out + errOut
}

func doctorServer() map[string]string {
	files := atBase()
	files["/www/.hoist/deployed.json"] = `{"schema":1,"commit":"abc"}`
	files["/www/backup/shop.sql"] = "CREATE TABLE"
	files["/www/vendor/acme/tests/T.php"] = "<?php"
	return files
}

func TestDoctorFindsExposedFiles(t *testing.T) {
	t.Parallel()
	dir := project(t, "staging")
	mem := fakeServer(t, doctorServer())
	s := &site{}
	s.start(t, dir, mem)
	doc, code, out := doctorJSON(t, dir)
	if code != 3 || doc.Result != "exposed" {
		t.Fatalf("code %d %+v\n%s", code, doc, out)
	}
	got := map[string]string{}
	for _, c := range doc.Checks {
		got[c.Path] = c.Result
	}
	if got[".hoist/deployed.json"] != "exposed" || got["backup/shop.sql"] != "exposed" || got["vendor/acme/tests/T.php"] != "exposed" {
		t.Errorf("checks %+v", doc.Checks)
	}
	plain, _, code := run(t, dir, "doctor")
	if code != 3 || !strings.Contains(plain, "3 files are served publicly") {
		t.Errorf("plain: code %d\n%s", code, plain)
	}
	for _, p := range s.paths {
		if p != "/.hoist/deployed.json" && p != "/backup/shop.sql" && p != "/vendor/acme/tests/T.php" {
			t.Errorf("fetched %s", p)
		}
	}
}

func TestDoctorWalksPublicDir(t *testing.T) {
	t.Parallel()
	dir := project(t, "staging")
	files := doctorServer()
	files["/www/public/backup.sql"] = "CREATE TABLE"
	mem := fakeServer(t, files)
	s := &site{}
	s.start(t, dir, mem)
	// Only files below public/ count, at URLs relative to it; .hoist/ lies outside the web root.
	write(t, dir, ".hoist/config.toml", strings.Replace(readFile(t, dir, ".hoist/config.toml"), "[targets.web]\n", "[targets.web]\npublic_dir = \"public\"\n", 1))
	doc, code, out := doctorJSON(t, dir)
	if code != 0 || len(doc.Checks) != 1 || doc.Checks[0].Path != "backup.sql" {
		t.Fatalf("code %d %+v\n%s", code, doc, out)
	}
	for _, p := range s.paths {
		if p != "/backup.sql" {
			t.Errorf("fetched %s", p)
		}
	}
}

func TestDoctorPassesWhenTheSiteRefuses(t *testing.T) {
	t.Parallel()
	dir := project(t, "staging")
	mem := fakeServer(t, doctorServer())
	s := &site{hidden: []string{"/.hoist/", "/backup/", "/vendor/"}}
	s.start(t, dir, mem)
	doc, code, out := doctorJSON(t, dir)
	if code != 0 || doc.Result != "ok" || len(doc.Checks) != 3 {
		t.Fatalf("code %d %+v\n%s", code, doc, out)
	}
}

func TestDoctorFrontControllerIsUnclearNotExposed(t *testing.T) {
	t.Parallel()
	dir := project(t, "staging")
	files := atBase()
	files["/www/.env"] = "APP_KEY=base64:0123456789abcdef"
	mem := fakeServer(t, files)
	(&site{routed: []string{"/.env"}}).start(t, dir, mem)
	doc, code, out := doctorJSON(t, dir)
	if code != 0 || doc.Result != "ok" || len(doc.Checks) != 1 || doc.Checks[0].Result != "unclear" {
		t.Fatalf("code %d %+v\n%s", code, doc, out)
	}
}

func TestDoctorNeedsAURL(t *testing.T) {
	t.Parallel()
	dir := project(t, "staging")
	fakeServer(t, atBase())
	_, errOut, code := run(t, dir, "doctor")
	if code != 2 || !strings.Contains(errOut, "has no url") {
		t.Fatalf("code %d\n%s", code, errOut)
	}
}

func TestPushWarnsWhenTheMarkerIsPublic(t *testing.T) {
	t.Parallel()
	dir := project(t, "staging")
	mem := fakeServer(t, atBase())
	(&site{}).start(t, dir, mem)
	out, errOut, code := run(t, dir, "push", "--yes", "--json")
	if code != 0 || !strings.Contains(out, "is publicly readable; run hoist doctor") {
		t.Fatalf("code %d\n%s\n%s", code, out, errOut)
	}
}

func TestDoctorNamesTheSFTPJSONFieldsHoistIgnores(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	write(t, dir, ".vscode/sftp.json", `{"host": "h.example.invalid", "username": "u", "remotePath": "/", "uploadOnSave": true, "watcher": {"files": "**/*"}}`)
	_, errOut, code := run(t, dir, "doctor")
	if code != exitUsage || !strings.Contains(errOut, "has no url") {
		t.Fatalf("code %d: %s", code, errOut)
	}
	out, _, _ := run(t, dir, "doctor", "--json")
	if !strings.Contains(out, `"vscode_ignored": [`) || !strings.Contains(out, `"field": "uploadOnSave"`) || !strings.Contains(out, `"field": "watcher"`) {
		t.Errorf("json: %s", out)
	}
	out, _, _ = run(t, dir, "doctor", "--plain")
	if !strings.Contains(out, "uploadOnSave: hoist uploads when you run hoist push") {
		t.Errorf("plain: %s", out)
	}
}
