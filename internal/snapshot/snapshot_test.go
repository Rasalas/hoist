package snapshot

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/rasalas/hoist/internal/remote"
	"github.com/rasalas/hoist/internal/remote/remotetest"
)

func server() *remotetest.Mem {
	return remotetest.NewMem(map[string]string{
		"/www/index.php":                     "<?php echo 1;",
		"/www/.htaccess":                     "Deny from all",
		"/www/sub dir/grüße.txt":             "hallo",
		"/www/cache/x.tmp":                   "cache",
		"/www/.hoist/deployed.json":          `{"schema":1}`,
		"/www/.index.php.hoist-1a2b3c4d.tmp": "leftover",
		"/www/deep/a/b/c.css":                "body{}",
	})
}

func take(t *testing.T, s Store, c remote.Client, base *Manifest, opt Options) (*Manifest, string) {
	t.Helper()
	id, dir, err := s.Create(time.Now(), "web")
	if err != nil {
		t.Fatal(err)
	}
	m := &Manifest{ID: id, Target: "web", RemoteRoot: "/www", CreatedAt: time.Now().UTC(), Paths: opt.Paths}
	files, _, errs := Scan(context.Background(), c, "/www", opt.Paths, opt.Skip, nil)
	for _, e := range errs {
		m.Errors = append(m.Errors, e.Error())
	}
	if base != nil {
		opt.Base, opt.BaseDir = base, s.Path(base.ID)
	}
	if err := Take(context.Background(), c, dir, m, files, opt); err != nil {
		t.Fatal(err)
	}
	return m, dir
}

func TestTakeCopiesEverythingButHoistFiles(t *testing.T) {
	s := Store{Dir: filepath.Join(t.TempDir(), "snapshots")}
	mem := server()
	m, dir := take(t, s, mem, nil, Options{Jobs: 3, Dial: func(context.Context) (remote.Client, error) { return mem, nil },
		Skip: func(rel string, isDir bool) bool { return rel == "cache" }})
	if !m.Complete || len(m.Files) != 4 {
		t.Fatalf("complete=%v files=%+v errors=%v", m.Complete, m.Files, m.Errors)
	}
	got, err := os.ReadFile(FilePath(dir, "sub dir/grüße.txt"))
	if err != nil || string(got) != "hallo" {
		t.Errorf("copy %q, %v", got, err)
	}
	for _, f := range m.Files {
		if strings.Contains(f.Path, ".hoist") || strings.HasPrefix(f.Path, "cache") || f.SHA256 == "" || f.ModTime.IsZero() {
			t.Errorf("unexpected entry %+v", f)
		}
	}
	for p, want := range map[string]os.FileMode{s.Dir: 0o700, dir: 0o700, FilePath(dir, "index.php"): 0o600, filepath.Join(dir, "manifest.json"): 0o600} {
		if fi, err := os.Stat(p); err != nil || fi.Mode().Perm() != want {
			t.Errorf("%s: mode %v, %v", p, fi.Mode().Perm(), err)
		}
	}
	if b, _ := os.ReadFile(filepath.Join(s.Dir, ".gitignore")); !strings.Contains(string(b), "*") {
		t.Error("snapshot folder needs a .gitignore")
	}
	loaded, err := s.Load(m.ID)
	if err != nil || len(loaded.Files) != 4 || !loaded.Complete {
		t.Errorf("load: %+v, %v", loaded, err)
	}
}

func TestIncrementalSnapshotsLinkUnchangedFiles(t *testing.T) {
	s := Store{Dir: filepath.Join(t.TempDir(), "snapshots")}
	mem := server()
	first, dir1 := take(t, s, mem, nil, Options{Jobs: 1})
	_ = mem.Upload(context.Background(), strings.NewReader("<?php echo 2;"), "/www/index.php")
	second, dir2 := take(t, s, mem, first, Options{Jobs: 2, Dial: func(context.Context) (remote.Client, error) { return mem, nil }})
	if second.Base != first.ID {
		t.Errorf("base = %q", second.Base)
	}
	same := func(rel string) bool {
		a, _ := os.Stat(FilePath(dir1, rel))
		b, _ := os.Stat(FilePath(dir2, rel))
		return os.SameFile(a, b)
	}
	if !same(".htaccess") || !same("deep/a/b/c.css") {
		t.Error("unchanged files should be hard links")
	}
	if same("index.php") {
		t.Error("changed file must be downloaded again")
	}
	if b, _ := os.ReadFile(FilePath(dir2, "index.php")); string(b) != "<?php echo 2;" {
		t.Errorf("index.php = %q", b)
	}
	if f, _ := second.File(".htaccess"); !f.Linked {
		t.Error("linked file not marked")
	}
	if f, _ := second.File("index.php"); f.Linked {
		t.Error("downloaded file marked as linked")
	}
}

func TestFailedDownloadsLeaveAnIncompleteSnapshot(t *testing.T) {
	s := Store{Dir: filepath.Join(t.TempDir(), "snapshots")}
	c := &remotetest.Faults{Client: server(), OnDownload: remotetest.FailOn("c.css")}
	m, _ := take(t, s, c, nil, Options{Jobs: 1})
	if m.Complete || len(m.Errors) != 1 || len(m.Files) != 4 {
		t.Fatalf("complete=%v errors=%v files=%d", m.Complete, m.Errors, len(m.Files))
	}
	if latest, _ := s.Latest("web", "/www", true); latest != nil {
		t.Error("an incomplete snapshot is not the latest complete one")
	}
	if latest, _ := s.Latest("web", "/www", false); latest == nil || latest.ID != m.ID {
		t.Error("it is still the latest snapshot")
	}
}

func TestArchiveRoundTrip(t *testing.T) {
	s := Store{Dir: filepath.Join(t.TempDir(), "snapshots")}
	m, _ := take(t, s, server(), nil, Options{Jobs: 1, Paths: []string{"sub dir", "index.php"}})
	if m.Full() || len(m.Files) != 2 {
		t.Fatalf("files %+v", m.Files)
	}
	p, err := s.Archive(m.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(s.Path(m.ID)); !os.IsNotExist(err) {
		t.Error("folder should be gone after archiving")
	}
	if fi, _ := os.Stat(p); fi.Mode().Perm() != 0o600 {
		t.Errorf("archive mode %v", fi.Mode().Perm())
	}
	all, err := s.List("web")
	if err != nil || len(all) != 1 || !all[0].Archive || len(all[0].Files) != 2 {
		t.Fatalf("list: %+v, %v", all, err)
	}
	dir, err := s.Extract(m.ID)
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	if b, _ := os.ReadFile(FilePath(dir, "sub dir/grüße.txt")); string(b) != "hallo" {
		t.Errorf("extracted %q", b)
	}
}

func TestCaseCollidingPathsAreKeptApart(t *testing.T) {
	s := Store{Dir: filepath.Join(t.TempDir(), "snapshots")}
	mem := remotetest.NewMem(map[string]string{"/www/Foo.php": "upper", "/www/foo.php": "lower", "/www/x.css": "x"})
	m, dir := take(t, s, mem, nil, Options{Jobs: 2, Dial: func(context.Context) (remote.Client, error) { return mem, nil }})
	if !m.Complete || len(m.Files) != 3 {
		t.Fatalf("complete=%v files=%+v errors=%v", m.Complete, m.Files, m.Errors)
	}
	upper, _ := m.File("Foo.php")
	lower, _ := m.File("foo.php")
	if upper.Stored != "" || !strings.HasPrefix(lower.Stored, "case/") {
		t.Fatalf("stored names %q and %q", upper.Stored, lower.Stored)
	}
	check := func(dir string, m *Manifest) {
		t.Helper()
		for rel, want := range map[string]string{"Foo.php": "upper", "foo.php": "lower", "x.css": "x"} {
			f, _ := m.File(rel)
			if b, err := os.ReadFile(f.Local(dir)); err != nil || string(b) != want {
				t.Errorf("%s = %q, %v", rel, b, err)
			}
		}
	}
	check(dir, m)

	next, dir2 := take(t, s, mem, m, Options{Jobs: 1})
	if f, _ := next.File("foo.php"); !f.Linked || f.Stored != lower.Stored {
		t.Errorf("incremental copy of foo.php: %+v", f)
	}
	check(dir2, next)

	if _, err := s.Archive(next.ID); err != nil {
		t.Fatal(err)
	}
	all, _ := s.List("web")
	ext, err := s.Extract(next.ID)
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(ext)
	check(ext, all[len(all)-1])
}
