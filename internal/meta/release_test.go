package meta

import (
	"context"
	"errors"
	"io/fs"
	"strings"
	"testing"
	"time"

	"github.com/rasalas/hoist/internal/remote/remotetest"
)

const commit = "8e41b07aa0c5f1d2e3b4a5968778695a4b3c2d1e"

func TestReleaseIDs(t *testing.T) {
	at := time.Date(2026, 12, 10, 10, 15, 0, 0, time.FixedZone("CET", 3600))
	id := NewReleaseID(at, commit, false)
	if id != "20261210T091500Z-8e41b07" || !IsReleaseID(id) {
		t.Errorf("id %q", id)
	}
	wip := NewReleaseID(at, commit, true)
	if wip != id+"-wip" || !IsReleaseID(wip) {
		t.Errorf("wip %q", wip)
	}
	if got, ok := ReleaseTime(wip); !ok || !got.Equal(at) {
		t.Errorf("time %v %v", got, ok)
	}
	for _, bad := range []string{"", "current", "20261210T091500Z", "20261210T091500Z-XYZ", id + "-dirty", "../" + id} {
		if IsReleaseID(bad) {
			t.Errorf("%q accepted", bad)
		}
	}
	if ReleasePath("app", id) != "app/releases/"+id || StagingPath("/srv/app", id) != "/srv/app/releases/"+id+".hoist-staging" ||
		CurrentPath("") != "current" || CurrentTempPath("app", "ab12") != "app/.current.hoist-ab12.tmp" ||
		ReleaseRecordPath("app", id) != "app/.hoist/releases/"+id+".json" || ReleaseSumsPath("app", id) != "app/.hoist/releases/"+id+".sha256" {
		t.Error("paths")
	}
}

func TestReservedCoversStagingAndCurrentTemp(t *testing.T) {
	id := NewReleaseID(time.Now(), commit, false)
	for _, p := range []string{"releases/" + id + ".hoist-staging", "app/releases/" + id + ".hoist-staging/index.php", ".current.hoist-0a1b.tmp", "app/.hoist/releases/" + id + ".json"} {
		if !IsReserved(p) {
			t.Errorf("%s not reserved", p)
		}
	}
	for _, p := range []string{"releases/" + id + "/index.php", "notes.hoist-staging", "current/index.php"} {
		if IsReserved(p) {
			t.Errorf("%s reserved", p)
		}
	}
}

func TestReleaseRecordRoundTrip(t *testing.T) {
	ctx := context.Background()
	m := remotetest.NewShellMem(nil)
	s := Store{C: m, Root: "app"}
	at := time.Date(2026, 12, 10, 9, 15, 0, 0, time.UTC)
	r := &ReleaseRecord{Schema: ReleaseSchema, ID: NewReleaseID(at, commit, true), State: ReleaseActive, Commit: commit,
		Uncommitted: true, Overlay: []string{"config/app.php"}, CreatedAt: at, HoistVersion: "dev", Target: "live"}
	if err := s.WriteRelease(ctx, r, "ab12"); err != nil {
		t.Fatal(err)
	}
	if _, ok := m.Get("app/.hoist/.htaccess"); !ok {
		t.Error("no .htaccess")
	}
	got, _, err := s.ReadRelease(ctx, r.ID)
	if err != nil || got.ID != r.ID || !got.Uncommitted || len(got.Overlay) != 1 || !got.ActivatedAt.IsZero() {
		t.Fatalf("%+v %v", got, err)
	}
	if strings.Contains(string(r.Encode()), "activated_at") {
		t.Error("zero activated_at written")
	}
	older := *r
	older.ID = NewReleaseID(at.Add(-time.Hour), commit, false)
	if err := s.WriteRelease(ctx, &older, ""); err != nil {
		t.Fatal(err)
	}
	if ids, err := s.ListReleases(ctx); err != nil || len(ids) != 2 || ids[0] != older.ID {
		t.Errorf("list %v %v", ids, err)
	}
	if _, _, err := s.ReadRelease(ctx, "20200101T000000Z-0000000"); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("missing record: %v", err)
	}
	if err := s.RemoveRelease(ctx, older.ID); err != nil {
		t.Fatal(err)
	}
	if ids, _ := s.ListReleases(ctx); len(ids) != 1 {
		t.Errorf("after remove %v", ids)
	}
	for name, raw := range map[string]string{
		"no schema": `{"id":"` + r.ID + `","state":"active","commit":"` + commit + `"}`,
		"bad id":    `{"schema":1,"id":"x","state":"active","commit":"` + commit + `"}`,
		"state":     `{"schema":1,"id":"` + r.ID + `","state":"live","commit":"` + commit + `"}`,
		"commit":    `{"schema":1,"id":"` + r.ID + `","state":"active","commit":"8e41b07"}`,
	} {
		if _, err := ParseReleaseRecord([]byte(raw)); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
}

func TestSums(t *testing.T) {
	ctx := context.Background()
	h := strings.Repeat("ab", 32)
	sums := map[string]string{"index.php": h, "a b/c.php": h, `odd\name`: h, "new\nline": h}
	raw := FormatSums(sums)
	if !strings.HasPrefix(string(raw), h+"  a b/c.php\n") || !strings.Contains(string(raw), `\`+h+`  new\nline`) {
		t.Errorf("format:\n%s", raw)
	}
	m := remotetest.NewShellMem(nil)
	s := Store{C: m, Root: "/srv/app"}
	if err := s.WriteReleaseSums(ctx, "20261210T091500Z-8e41b07", raw, ""); err != nil {
		t.Fatal(err)
	}
	got, err := s.ReadReleaseSums(ctx, "20261210T091500Z-8e41b07")
	if err != nil || len(got) != 4 || got["new\nline"] != h || got[`odd\name`] != h {
		t.Errorf("%v %v", got, err)
	}
	if _, err := ParseSums([]byte("nope\n")); err == nil {
		t.Error("bad line accepted")
	}
}

func TestFindReleaseLeftovers(t *testing.T) {
	ctx := context.Background()
	id := NewReleaseID(time.Now(), commit, false)
	m := remotetest.NewShellMem(map[string]string{
		"app/releases/" + id + "/index.php":               "x",
		"app/releases/" + id + "-wip.hoist-staging/a.php": "x",
		"app/releases/notes.hoist-staging/a.php":          "x",
		"app/index.php":                                   "x",
	})
	if err := m.Symlink(ctx, "releases/"+id, "app/.current.hoist-0a1b2c3d.tmp"); err != nil {
		t.Fatal(err)
	}
	got, err := FindReleaseLeftovers(ctx, m, "app")
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range got {
		names = append(names, e.Name)
	}
	if strings.Join(names, ",") != ".current.hoist-0a1b2c3d.tmp,"+id+"-wip.hoist-staging" {
		t.Errorf("leftovers %v", names)
	}
	if got, err := FindReleaseLeftovers(ctx, remotetest.NewShellMem(nil), "app"); err != nil || len(got) != 0 {
		t.Errorf("empty server: %v %v", got, err)
	}
}

func TestMarkerReleaseFieldsAreAdditive(t *testing.T) {
	m, err := ParseMarker([]byte(`{"schema":1,"commit":"` + commit + `","release":"20261210T091500Z-8e41b07-wip","uncommitted":true,"overlay":["a.php"]}`))
	if err != nil || m.Release != "20261210T091500Z-8e41b07-wip" || len(m.Overlay) != 1 {
		t.Fatalf("%+v %v", m, err)
	}
	plain := (&Marker{Schema: 1, Commit: commit}).Encode()
	if strings.Contains(string(plain), "release") || strings.Contains(string(plain), "overlay") {
		t.Errorf("empty fields written:\n%s", plain)
	}
}
