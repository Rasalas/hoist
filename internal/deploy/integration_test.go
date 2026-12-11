//go:build integration

// Engine tests against the Docker servers in testdata/servers.
// Run: go test -tags integration -p 1 ./...
package deploy

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/rasalas/hoist/internal/gitdiff"
	"github.com/rasalas/hoist/internal/meta"
	"github.com/rasalas/hoist/internal/remote"
	"github.com/rasalas/hoist/internal/remote/remotetest"
	"github.com/rasalas/hoist/internal/remote/testservers"
)

func TestMain(m *testing.M) { testservers.Main(m) }

// live is a local tree, a fresh remote root on one server and a backup folder.
type live struct {
	t      *testing.T
	c      remote.Client
	root   string
	local  string
	backup string
}

func newLive(t *testing.T, s testservers.Server, local, server map[string]string) *live {
	l := &live{t: t, root: testservers.Root(t), local: t.TempDir(), backup: t.TempDir()}
	l.c = s.Dial(t, l.root)
	writeFiles(t, l.local, local)
	for rel, content := range server {
		p := remote.Join(l.root, rel)
		if err := l.c.MkdirAll(context.Background(), filepathDir(p)); err != nil {
			t.Fatal(err)
		}
		if err := l.c.Upload(context.Background(), strings.NewReader(content), p); err != nil {
			t.Fatal(err)
		}
	}
	return l
}

func filepathDir(p string) string { return p[:strings.LastIndex(p, "/")] }

func (l *live) up(rel string, kind gitdiff.Kind) Item {
	p := filepath.Join(l.local, filepath.FromSlash(rel))
	fi, err := os.Stat(p)
	if err != nil {
		l.t.Fatal(err)
	}
	return Item{Op: Upload, Kind: kind, Rel: rel, Local: p, Remote: remote.Join(l.root, rel), Size: fi.Size()}
}

func (l *live) del(rel string) Item {
	return Item{Op: Delete, Kind: gitdiff.Deleted, Rel: rel, Remote: remote.Join(l.root, rel)}
}

func (l *live) job(c remote.Client, ups, dels []Item, base BaseFunc) *Job {
	l.t.Helper()
	in, err := Inspect(context.Background(), c, l.root, append(append([]Item{}, ups...), dels...), base, l.backup, nil)
	if err != nil {
		l.t.Fatal(err)
	}
	_, raw, err := meta.Store{C: c, Root: l.root}.ReadMarker(context.Background())
	if err != nil {
		l.t.Fatal(err)
	}
	return &Job{RemoteRoot: l.root, Uploads: ups, Deletes: dels, Temp: true, Inspection: in, BackupDir: l.backup,
		Manifest: &Manifest{ID: "it", Kind: KindDeploy, Target: "it", RemoteRoot: l.root, HadMarker: raw != nil, PreviousMarker: raw},
		Marker:   (&meta.Marker{Schema: 1, Commit: sha1, Target: "it"}).Encode()}
}

// files downloads everything below the root, by relative path.
func (l *live) files() map[string]string {
	l.t.Helper()
	out := map[string]string{}
	err := remote.Walk(context.Background(), l.c, l.root, func(e remote.Entry) error {
		if e.IsDir {
			return nil
		}
		var buf bytes.Buffer
		if err := l.c.Download(context.Background(), e.Path, &buf, 0); err != nil {
			return err
		}
		out[strings.TrimPrefix(e.Path, l.root+"/")] = buf.String()
		return nil
	})
	if err != nil {
		l.t.Fatal(err)
	}
	return out
}

func (l *live) dirExists(rel string) bool {
	_, err := l.c.List(context.Background(), remote.Join(l.root, rel))
	return err == nil
}

var (
	itLocal  = map[string]string{"index.php": "v2", ".htaccess": "H2", "sub dir/new.css": "N", "sub dir/grüße ä.txt": "U"}
	itServer = map[string]string{"index.php": "v1", ".htaccess": "H1", "old.php": "O", "keep.txt": "K"}
)

func (l *live) items() ([]Item, []Item) {
	return []Item{l.up(".htaccess", gitdiff.Modified), l.up("index.php", gitdiff.Modified), l.up("sub dir/grüße ä.txt", gitdiff.Added), l.up("sub dir/new.css", gitdiff.Added)},
		[]Item{l.del("old.php")}
}

func TestLivePhase1FailureChangesNothing(t *testing.T) {
	testservers.Each(t, func(t *testing.T, s testservers.Server) {
		l := newLive(t, s, itLocal, itServer)
		before := l.files()
		fc := &remotetest.Faults{Client: l.c, OnUpload: func(p string) error {
			if strings.Contains(p, ".new.css.hoist-") {
				return remotetest.ErrInjected
			}
			return nil
		}}
		ups, dels := l.items()
		out := execute(context.Background(), fc, l.job(fc, ups, dels, nil), nil)
		if out.State != Unchanged || out.Stage != StageUpload {
			t.Fatalf("outcome = %+v", out)
		}
		if got := l.files(); !reflect.DeepEqual(got, before) {
			t.Errorf("server changed (temp files left?):\nbefore %v\nafter  %v", before, got)
		}
		if l.dirExists("sub dir") {
			t.Error("folder created for the temp file is still there")
		}
	})
}

func TestLivePhase2FailureRestores(t *testing.T) {
	testservers.Each(t, func(t *testing.T, s testservers.Server) {
		l := newLive(t, s, itLocal, itServer)
		before := l.files()
		fc := &remotetest.Faults{Client: l.c, OnRename: func(from, to string) error {
			if strings.HasSuffix(to, "/new.css") {
				return remotetest.ErrInjected
			}
			return nil
		}}
		ups, dels := l.items()
		out := execute(context.Background(), fc, l.job(fc, ups, dels, nil), nil)
		if out.State != Restored || out.Stage != StageSwap || len(out.RestoreErrs) != 0 {
			t.Fatalf("outcome = %+v", out)
		}
		if got := l.files(); !reflect.DeepEqual(got, before) {
			t.Errorf("not restored:\nbefore %v\nafter  %v", before, got)
		}
	})
}

func TestLiveDeployVerifyRollback(t *testing.T) {
	testservers.Each(t, func(t *testing.T, s testservers.Server) {
		ctx := context.Background()
		l := newLive(t, s, itLocal, itServer)
		before := l.files()
		ups, dels := l.items()
		job := l.job(l.c, ups, dels, baseOf(map[string]string{"index.php": "v1", ".htaccess": "H1", "old.php": "O"}))
		if d := job.Inspection.Drifted(append(append([]Item{}, ups...), dels...)); len(d) != 0 {
			t.Fatalf("unexpected drift: %+v", d)
		}
		out := execute(ctx, l.c, job, nil)
		if out.State != Complete {
			t.Fatalf("deploy: %+v", out)
		}
		got := l.files()
		want := map[string]string{"index.php": "v2", ".htaccess": "H2", "sub dir/new.css": "N", "sub dir/grüße ä.txt": "U", "keep.txt": "K"}
		for k, v := range want {
			if got[k] != v {
				t.Errorf("%s = %q, want %q", k, got[k], v)
			}
		}
		if _, ok := got["old.php"]; ok {
			t.Error("old.php should be deleted")
		}
		for p := range got {
			if meta.IsLeftover(filepath.Base(p)) {
				t.Errorf("temp file left: %s", p)
			}
		}
		m, _, err := meta.Store{C: l.c, Root: l.root}.ReadMarker(context.Background())
		if err != nil || m == nil || m.Commit != sha1 {
			t.Fatalf("marker = %+v, %v", m, err)
		}
		if !strings.Contains(got[".hoist/.htaccess"], "Require all denied") {
			t.Error("marker folder is not protected")
		}

		// verify: everything matches, by content and by size.
		var wants []Want
		for _, it := range ups {
			data, _ := os.ReadFile(it.Local)
			wants = append(wants, Want{Rel: it.Rel, Remote: it.Remote, Size: it.Size, Content: func() ([]byte, error) { return data, nil }})
		}
		wants = append(wants, Want{Rel: "old.php", Remote: remote.Join(l.root, "old.php"), Absent: true})
		for _, fast := range []bool{false, true} {
			checks, err := Verify(ctx, l.c, wants, VerifyOptions{Fast: fast})
			if err != nil {
				t.Fatal(err)
			}
			for _, ch := range checks {
				if ch.Status != VerifyOK {
					t.Errorf("verify fast=%v: %+v", fast, ch)
				}
			}
		}
		known := map[string]bool{}
		for _, w := range wants {
			known[w.Remote] = true
		}
		extra, err := Extra(context.Background(), l.c, l.root, l.root, known, func(string, bool) bool { return false })
		if err != nil || len(extra) != 1 || extra[0].Rel != "keep.txt" {
			t.Errorf("extra = %+v, %v", extra, err)
		}

		// rollback: the server is back where it started, marker removed.
		rp, err := (FilePhase{}).PlanRollback(job.Manifest, l.backup)
		if err != nil {
			t.Fatal(err)
		}
		rb := t.TempDir()
		items := append(append([]Item{}, rp.Uploads...), rp.Deletes...)
		in, err := Inspect(ctx, l.c, l.root, items, func(it Item) (Expect, error) { return rp.Expect[it.Remote], nil }, rb, nil)
		if err != nil {
			t.Fatal(err)
		}
		if d := in.Drifted(items); len(d) != 0 {
			t.Fatalf("rollback drift: %+v", d)
		}
		out = execute(ctx, l.c, &Job{RemoteRoot: l.root, Uploads: rp.Uploads, Deletes: rp.Deletes, Temp: true, Inspection: in,
			BackupDir: rb, Manifest: &Manifest{ID: "rb", Kind: KindRollback}, Marker: rp.Marker, RemoveMarker: rp.RemoveMarker, RemoveDirs: rp.RemoveDirs}, nil)
		if out.State != Complete {
			t.Fatalf("rollback: %+v", out)
		}
		after := l.files()
		delete(after, ".hoist/.htaccess")
		if !reflect.DeepEqual(after, before) {
			t.Errorf("rollback did not restore:\nbefore %v\nafter  %v", before, after)
		}
		if l.dirExists("sub dir") {
			t.Error("folder the deploy created should be gone")
		}
	})
}

func TestLiveDriftAndVerifyMismatch(t *testing.T) {
	testservers.Each(t, func(t *testing.T, s testservers.Server) {
		ctx := context.Background()
		l := newLive(t, s, itLocal, map[string]string{"index.php": "hotfix", "keep.txt": "K"})
		ups, _ := l.items()
		in, err := Inspect(ctx, l.c, l.root, ups, baseOf(map[string]string{"index.php": "v1", ".htaccess": "H1"}), l.backup, nil)
		if err != nil {
			t.Fatal(err)
		}
		drift := map[string]string{}
		for _, st := range in.Drifted(ups) {
			drift[st.Item.Rel] = st.Drift
		}
		if drift["index.php"] != "changed on the server since the base" || len(drift) != 1 {
			t.Errorf("drift = %v", drift)
		}
		data, _ := os.ReadFile(filepath.Join(l.backup, "files", "index.php"))
		if string(data) != "hotfix" {
			t.Errorf("backup copy = %q", data)
		}
		// Same size, different content: only the content check notices.
		want := []Want{{Rel: "keep.txt", Remote: remote.Join(l.root, "keep.txt"), Size: 1, Content: func() ([]byte, error) { return []byte("X"), nil }}}
		if ch, _ := Verify(ctx, l.c, want, VerifyOptions{}); ch[0].Status != VerifyDiffers {
			t.Errorf("content check = %+v", ch)
		}
		if ch, _ := Verify(ctx, l.c, want, VerifyOptions{Fast: true}); ch[0].Status != VerifyOK || !ch[0].SizeOnly {
			t.Errorf("--fast = %+v", ch)
		}
	})
}

// dropSessions kills every session of s server-side, as an idle timeout or
// a network hiccup would.
func dropSessions(t *testing.T, s testservers.Server) {
	t.Helper()
	if out, err := exec.Command("docker", "compose", "-f", testservers.ComposeFile(), "exec", "-T", s.Name, "pkill", "-P", "1").CombinedOutput(); err != nil {
		t.Fatalf("drop sessions: %v\n%s", err, out)
	}
	time.Sleep(200 * time.Millisecond)
}

// TestLiveRunSurvivesADroppedSession drops the session once mid-upload and
// once just before a rename; the run reconnects and completes.
func TestLiveRunSurvivesADroppedSession(t *testing.T) {
	testservers.Each(t, func(t *testing.T, s testservers.Server) {
		for _, at := range []string{"upload", "rename"} {
			t.Run(at, func(t *testing.T) {
				l := newLive(t, s, itLocal, itServer)
				opts := s.Options(t, l.root)
				first, err := remote.Dial(context.Background(), opts)
				if err != nil {
					t.Fatal(err)
				}
				dropped := false
				drop := func(hit bool) error {
					if hit && !dropped {
						dropped = true
						dropSessions(t, s)
					}
					return nil
				}
				fc := &remotetest.Faults{Client: first}
				if at == "upload" {
					fc.OnUpload = func(p string) error { return drop(strings.Contains(p, ".new.css.hoist-")) }
				} else {
					fc.OnRename = func(from, to string) error { return drop(strings.HasSuffix(to, "/index.php")) }
				}
				rc := remote.Reconnecting(fc, remote.DialFunc(func(ctx context.Context) (remote.Client, error) { return remote.Dial(ctx, opts) }))
				defer rc.Close()
				l.c = rc // the drop ends every session, the fixture's too
				ups, dels := l.items()
				job := l.job(rc, ups, dels, nil)
				job.RetryDelays = []time.Duration{100 * time.Millisecond, 500 * time.Millisecond}
				out := execute(context.Background(), rc, job, nil)
				if !dropped {
					t.Fatal("the session was never dropped")
				}
				if out.State != Complete || len(out.Warnings) == 0 {
					t.Fatalf("outcome = %+v", out)
				}
				got := l.files()
				for k, v := range map[string]string{"index.php": "v2", ".htaccess": "H2", "sub dir/new.css": "N", "keep.txt": "K"} {
					if got[k] != v {
						t.Errorf("%s = %q, want %q", k, got[k], v)
					}
				}
				for p := range got {
					if meta.IsLeftover(filepath.Base(p)) {
						t.Errorf("temp file left: %s", p)
					}
				}
			})
		}
	})
}
