package deploy

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/rasalas/hoist/internal/gitdiff"
	"github.com/rasalas/hoist/internal/meta"
	"github.com/rasalas/hoist/internal/remote"
	"github.com/rasalas/hoist/internal/remote/remotetest"
)

func sumOf(s string) string {
	b := sha256.Sum256([]byte(s))
	return hex.EncodeToString(b[:])
}

func local(f *fixture, rel string) LocalInclude {
	it := f.up(rel, gitdiff.Modified)
	it.Include = true
	b := sha256.Sum256([]byte(mustRead(f.t, it.Local)))
	return LocalInclude{Item: it, Sum: b}
}

func TestCompareIncludesUsesTheManifest(t *testing.T) {
	f := newFixture(t,
		map[string]string{"v/a/x.php": "x", "v/a/y.php": "y2", "v/b/z.php": "z", "v/c/new.php": "n", "v/d/t.php": "t", "v/d/u.php": "u"},
		map[string]string{"www/v/a/x.php": "x", "www/v/a/y.php": "y1", "www/v/b/z.php": "z", "www/v/gone.php": "g", "www/v/d/t.php": "tampered"})
	man := meta.NewIncludes()
	for p, c := range map[string]string{"v/a/x.php": "x", "v/a/y.php": "y1", "v/b/z.php": "z", "v/gone.php": "g", "v/d/t.php": "t"} {
		st, _ := f.srv.Stat(context.Background(), "www/"+p)
		man.Files[p] = meta.IncludeEntry{SHA256: sumOf(c), Size: int64(len(c)), ModTime: st.ModTime}
	}
	// t.php was changed on the server after hoist recorded it.
	e := man.Files["v/d/t.php"]
	e.ModTime = e.ModTime.Add(-time.Hour)
	man.Files["v/d/t.php"] = e
	_ = f.srv.Upload(context.Background(), strings.NewReader("t"), "www/v/d/t.php") // same size as recorded, later time

	var loc []LocalInclude
	for _, p := range []string{"v/a/x.php", "v/a/y.php", "v/b/z.php", "v/c/new.php", "v/d/t.php", "v/d/u.php"} {
		loc = append(loc, local(f, p))
	}
	lc := &listLog{Client: f.srv}
	chk, err := CompareIncludes(context.Background(), lc, "www", loc, man, func(rel string) bool { return rel == "v/gone.php" })
	if err != nil {
		t.Fatal(err)
	}
	var ups []string
	for _, it := range chk.Uploads {
		ups = append(ups, it.Kind.String()+" "+it.Rel)
	}
	if strings.Join(ups, ",") != "M v/a/y.php,A v/c/new.php,M v/d/t.php,A v/d/u.php" {
		t.Errorf("uploads %v", ups)
	}
	if len(chk.Deletes) != 1 || chk.Deletes[0].Rel != "v/gone.php" || !chk.Deletes[0].Include {
		t.Errorf("deletes %+v", chk.Deletes)
	}
	if strings.Join(chk.Tampered, ",") != "v/d/t.php" || chk.Unchanged != 2 {
		t.Errorf("tampered %v unchanged %d", chk.Tampered, chk.Unchanged)
	}
	sort.Strings(lc.dirs)
	if strings.Join(lc.dirs, ",") != "www/v/a,www/v/d" {
		t.Errorf("listed %v; v/b matches the manifest and v/c has nothing to trust", lc.dirs)
	}

	// Equal trees: nothing is listed.
	lc.dirs = nil
	same := meta.NewIncludes()
	for _, l := range loc {
		same.Files[l.Item.Rel] = meta.IncludeEntry{SHA256: hex.EncodeToString(l.Sum[:]), Size: l.Item.Size}
	}
	chk, err = CompareIncludes(context.Background(), lc, "www", loc, same, func(string) bool { return false })
	if err != nil || len(chk.Uploads)+len(chk.Deletes) != 0 || chk.Unchanged != 6 || len(lc.dirs) != 0 {
		t.Errorf("equal trees: %+v %v listed %v", chk, err, lc.dirs)
	}
}

func TestRunUpdatesTheIncludeManifest(t *testing.T) {
	f := newFixture(t, map[string]string{"v/a.php": "A2", "v/b.php": "B", "app.php": "P2"},
		map[string]string{"www/v/a.php": "A1", "www/v/b.php": "B", "www/v/old.php": "O", "www/app.php": "P1"})
	prev := meta.NewIncludes()
	prev.Files["v/a.php"] = meta.IncludeEntry{SHA256: sumOf("A1"), Size: 2}
	prev.Files["v/old.php"] = meta.IncludeEntry{SHA256: sumOf("O"), Size: 1}
	prevRaw := prev.Encode()
	a, b := f.up("v/a.php", gitdiff.Modified), f.up("v/b.php", gitdiff.Modified)
	a.Include, b.Include = true, true
	old := del("v/old.php")
	old.Include = true
	spec := Spec{Kind: KindDeploy, Target: "t", RemoteRoot: "www", Temp: true, Backups: Backups{Dir: t.TempDir()},
		Uploads: []Item{a, b, f.up("app.php", gitdiff.Modified)}, Deletes: []Item{old},
		Includes: prev, IncludesRaw: prevRaw, IncludesKnown: true}
	p, err := Prepare(context.Background(), f.srv, spec, nil)
	if err != nil {
		t.Fatal(err)
	}
	appr, err := Authorize(p, Request{Uploads: p.Uploads(), Deletes: p.Deletes(), Armed: true, Confirm: ConfirmYes})
	if err != nil {
		t.Fatal(err)
	}
	out := Execute(context.Background(), appr, nil)
	if out.State != Complete || out.Includes == nil {
		t.Fatalf("%+v", out)
	}
	got, err := meta.ParseIncludes([]byte(mustGet(t, f, "www/.hoist/includes.json")))
	if err != nil {
		t.Fatal(err)
	}
	var keys []string
	for k := range got.Files {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	if strings.Join(keys, ",") != "v/a.php,v/b.php" || got.Files["v/a.php"].SHA256 != sumOf("A2") || got.Files["v/b.php"].SHA256 != sumOf("B") {
		t.Errorf("manifest %+v (app.php is no include file; b.php was identical)", got.Files)
	}
	if got.Files["v/a.php"].ModTime.IsZero() {
		t.Error("the server's time of an uploaded file should be recorded")
	}
	if !strings.Contains(mustGet(t, f, "www/.hoist/.htaccess"), "Deny") {
		t.Error("the manifest folder must be protected")
	}
}

func TestFailedSwapPutsTheIncludeManifestBack(t *testing.T) {
	f := newFixture(t, map[string]string{"v/a.php": "A2", "v/b.php": "B2"},
		map[string]string{"www/v/a.php": "A1", "www/v/b.php": "B1"})
	prev := meta.NewIncludes()
	prev.Files["v/a.php"] = meta.IncludeEntry{SHA256: sumOf("A1"), Size: 2}
	prevRaw := prev.Encode()
	_ = f.srv.MkdirAll(context.Background(), "www/.hoist")
	if err := f.srv.Upload(context.Background(), strings.NewReader(string(prevRaw)), "www/.hoist/includes.json"); err != nil {
		t.Fatal(err)
	}
	a, b := f.up("v/a.php", gitdiff.Modified), f.up("v/b.php", gitdiff.Modified)
	a.Include, b.Include = true, true
	faults := &remotetest.Faults{Client: f.srv, OnRename: func(from, to string) error {
		if strings.HasSuffix(to, "v/b.php") {
			return remotetest.ErrInjected
		}
		return nil
	}}
	spec := Spec{Kind: KindDeploy, Target: "t", RemoteRoot: "www", Temp: true, Backups: Backups{Dir: t.TempDir()},
		Uploads: []Item{a, b}}
	p, err := Prepare(context.Background(), faults, spec, nil)
	if err != nil {
		t.Fatal(err)
	}
	if p.Spec().Includes == nil {
		t.Fatal("Prepare should read the manifest when the caller did not")
	}
	appr, _ := Authorize(p, Request{Uploads: p.Uploads(), Confirm: ConfirmYes})
	out := Execute(context.Background(), appr, nil)
	if out.State != Restored {
		t.Fatalf("%+v", out)
	}
	if got := mustGet(t, f, "www/.hoist/includes.json"); got != string(prevRaw) {
		t.Errorf("manifest after a restored run = %s", got)
	}
	if got := mustGet(t, f, "www/v/a.php"); got != "A1" {
		t.Errorf("a.php = %q", got)
	}
}

func mustRead(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Clean(p))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// listLog records listed folders.
type listLog struct {
	remote.Client
	dirs []string
}

func (l *listLog) List(ctx context.Context, dir string) ([]remote.Entry, error) {
	l.dirs = append(l.dirs, dir)
	return l.Client.List(ctx, dir)
}
