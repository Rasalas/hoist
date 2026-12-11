package meta

import (
	"context"
	"errors"
	"path"
	"strings"
	"testing"

	"github.com/rasalas/hoist/internal/remote/remotetest"
)

var ctx = context.Background()

const marker = `{"schema":1,"commit":"0123456789abcdef0123456789abcdef01234567","target":"web"}`

func TestReadStateWithoutFolder(t *testing.T) {
	st, err := Store{C: remotetest.NewMem(map[string]string{"/www/index.php": "x"}), Root: "/www"}.ReadState(ctx)
	if err != nil || st.Exists || st.Marker != nil || st.MarkerRaw != nil || st.Htaccess {
		t.Fatalf("state %+v, %v", st, err)
	}
}

func TestReadStateWithFiles(t *testing.T) {
	mem := remotetest.NewMem(map[string]string{
		"/www/.hoist/deployed.json":                      marker,
		"/www/.hoist/.htaccess":                          Htaccess,
		"/www/.hoist/.deployed.json.hoist-0a1b2c3d.tmp":  "partial",
		"/www/.hoist/notes.txt":                          "someone else's",
		"/www/.hoist/backups/old/manifest.json":          "{}",
		"/www/.hoist/.deployed.json.hoist-0a1b.tmp.bak":  "aside",
		"/www/.hoist/.deployed.json.hoist-zz.tmp":        "not ours",
		"/www/.hoist/.deployed.json.hoist-0a1b2c3d.tmpx": "not ours",
	})
	st, err := Store{C: mem, Root: "/www"}.ReadState(ctx)
	if err != nil || !st.Exists || !st.Htaccess || st.Marker == nil || st.Marker.Target != "web" || string(st.MarkerRaw) != marker {
		t.Fatalf("state %+v, %v", st, err)
	}
	want := []string{"/www/.hoist/.deployed.json.hoist-0a1b.tmp.bak", "/www/.hoist/.deployed.json.hoist-0a1b2c3d.tmp"}
	if strings.Join(st.Leftovers, ",") != strings.Join(want, ",") {
		t.Errorf("leftovers %v, want %v", st.Leftovers, want)
	}
}

func TestReadStateKeepsADamagedMarker(t *testing.T) {
	mem := remotetest.NewMem(map[string]string{"/www/.hoist/deployed.json": "{not json"})
	m, raw, err := Store{C: mem, Root: "/www"}.ReadMarker(ctx)
	if m != nil || string(raw) != "{not json" || err == nil || !strings.Contains(err.Error(), "invalid deploy marker") {
		t.Fatalf("marker %v, raw %q, err %v", m, raw, err)
	}
}

func TestWriteAndRemoveMarker(t *testing.T) {
	mem := remotetest.NewMem(nil)
	s := Store{C: mem, Root: "www"}
	if err := s.WriteMarker(ctx, []byte(marker), "0a1b2c3d"); err != nil {
		t.Fatal(err)
	}
	if got, _ := mem.Get("www/.hoist/deployed.json"); got != marker {
		t.Errorf("marker = %q", got)
	}
	if got, _ := mem.Get("www/.hoist/.htaccess"); got != Htaccess {
		t.Errorf(".htaccess = %q", got)
	}
	for _, p := range mem.Paths() {
		if IsLeftover(path.Base(p)) {
			t.Errorf("temp file %s left behind", p)
		}
	}
	if err := s.RemoveMarker(ctx); err != nil {
		t.Fatal(err)
	}
	if err := s.RemoveMarker(ctx); err != nil {
		t.Fatalf("removing a missing marker: %v", err)
	}
	if _, ok := mem.Get("www/.hoist/deployed.json"); ok {
		t.Error("marker still there")
	}
}

func TestIsReserved(t *testing.T) {
	for p, want := range map[string]bool{
		".hoist":                             true,
		".hoist/deployed.json":               true,
		"/var/www/.hoist/.htaccess":          true,
		"sub/.hoist/x":                       true,
		".app.css.hoist-0a1b2c3d.tmp":        true,
		"css/.app.css.hoist-0a1b2c3d.tmp":    true,
		"css/.app.css.hoist-0a1b.tmp.bak":    true,
		"css/app.css":                        false,
		".hoistrc":                           false,
		"hoist/deployed.json":                false,
		"css/.app.css.hoist-zz.tmp":          false,
		"css/app.css.hoist-0a1b2c3d.tmp":     false,
		"wp-content/uploads/.hoist-notes.md": false,
		"public/hoist-agent-0123456789abcdef0123456789abcdef.php": true,
		".hoist/hoist-agent-0123456789abcdef0123456789abcdef.seq": true,
		"hoist-agent-0123456789abcdef0123456789abcdef.status":     true,
		"public/hoist-agent-0123.php":                             false,
		"hoist-agent-0123456789abcdef0123456789abcdef.php.txt":    false,
		"hoist-opcache-0123456789abcdef0123456789abcdef.php":      true,
	} {
		if IsReserved(p) != want {
			t.Errorf("IsReserved(%q) != %v", p, want)
		}
	}
}

func TestTempNamesStayInTheirFolderAndAreLeftovers(t *testing.T) {
	id := NewRunID()
	tmp := TempName("/www/css/app.css", id)
	if !strings.HasPrefix(tmp, "/www/css/.app.css.hoist-") || !strings.HasSuffix(tmp, ".tmp") {
		t.Errorf("TempName = %q", tmp)
	}
	if !IsLeftover(path.Base(tmp)) || !IsLeftover(path.Base(AsideName("/www/css/app.css", id))) {
		t.Error("temp and set-aside names must be recognized as leftovers")
	}
}

// noOverwrite refuses to rename onto an existing file, like some FTP servers.
func noOverwrite(mem *remotetest.Mem, failTo string) *remotetest.Faults {
	return &remotetest.Faults{Client: mem, OnRename: func(from, to string) error {
		if _, exists := mem.Get(to); exists {
			return errors.New("550 file exists")
		}
		if to == failTo && strings.HasSuffix(from, ".tmp") {
			return errors.New("550 denied")
		}
		return nil
	}}
}

func TestReplaceMovesTheOldFileAside(t *testing.T) {
	mem := remotetest.NewMem(map[string]string{"/w/a": "old", "/w/.a.hoist-01.tmp": "new"})
	if err := Replace(ctx, noOverwrite(mem, ""), "/w/.a.hoist-01.tmp", "/w/a", "01"); err != nil {
		t.Fatal(err)
	}
	if got, _ := mem.Get("/w/a"); got != "new" || len(mem.Paths()) != 1 {
		t.Errorf("files %v, a = %q", mem.Paths(), got)
	}
}

func TestReplaceRestoresTheOldFileOnFailure(t *testing.T) {
	mem := remotetest.NewMem(map[string]string{"/w/a": "old", "/w/.a.hoist-01.tmp": "new"})
	if err := Replace(ctx, noOverwrite(mem, "/w/a"), "/w/.a.hoist-01.tmp", "/w/a", "01"); err == nil {
		t.Fatal("expected an error")
	}
	if got, _ := mem.Get("/w/a"); got != "old" || len(mem.Paths()) != 1 {
		t.Errorf("old file not restored or temp left: %v", mem.Paths())
	}
}

func TestCleanLeftoversOnlyTouchesTempNames(t *testing.T) {
	mem := remotetest.NewMem(map[string]string{"/w/.a.hoist-01.tmp": "x", "/w/index.php": "keep"})
	cleaned, problems := Store{C: mem, Root: "/w"}.CleanLeftovers(ctx, []string{"/w/.a.hoist-01.tmp", "/w/index.php", "/w/.gone.hoist-02.tmp"})
	if len(cleaned) != 2 || len(problems) != 1 || !strings.Contains(problems[0].Error(), "not a hoist temp file") {
		t.Fatalf("cleaned %v, problems %v", cleaned, problems)
	}
	if _, ok := mem.Get("/w/index.php"); !ok {
		t.Error("a site file was removed")
	}
}

func TestMarkerOverlay(t *testing.T) {
	sum := strings.Repeat("ab", 32)
	m := &Marker{Schema: 1, Commit: strings.Repeat("a", 40)}
	m.SetOverlay(map[string]OverlayFile{"b.php": {SHA256: sum, Size: 3}, "a.php": {}})
	if !m.Uncommitted || strings.Join(m.Overlay, ",") != "a.php,b.php" || len(m.OverlayFiles) != 1 {
		t.Fatalf("SetOverlay: %+v", m)
	}
	got, err := ParseMarker(m.Encode())
	if err != nil {
		t.Fatal(err)
	}
	got.Overlay = append(got.Overlay, "../etc/passwd", ".hoist/deployed.json", "/abs")
	e := got.OverlayEntries()
	if len(e) != 2 || e["b.php"].SHA256 != sum || e["a.php"] != (OverlayFile{}) {
		t.Errorf("OverlayEntries: %v", e)
	}
	m.SetOverlay(nil)
	if m.Uncommitted || m.Overlay != nil || m.OverlayFiles != nil {
		t.Errorf("empty overlay: %+v", m)
	}
}
