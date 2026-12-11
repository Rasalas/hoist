package demo

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

// hold keeps dir from being removed until release, as a process working in
// it does on Windows.
func hold(t *testing.T, dir string) (release func()) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	f, err := os.Create(filepath.Join(dir, "held"))
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS == "windows" {
		return func() { _ = f.Close() } // an open file cannot be deleted
	}
	_ = f.Close()
	if os.Geteuid() == 0 {
		t.Skip("root removes files from read-only folders")
	}
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
	return func() { _ = os.Chmod(dir, 0o700) }
}

func session(t *testing.T, dir string, st state) *Session {
	t.Helper()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	s := &Session{Dir: dir, state: st}
	if err := s.save(); err != nil {
		t.Fatal(err)
	}
	return s
}

func exists(p string) bool {
	_, err := os.Lstat(p)
	return err == nil
}

// A folder the demo could not remove keeps its marked session file, and
// the next start removes it, and nothing else in the temp folder.
func TestRemoveLeavesAMarkedFolderForTheNextStart(t *testing.T) {
	t.Parallel()
	parent := t.TempDir()
	s := session(t, filepath.Join(parent, dirPrefix+"1"), state{Hoist: "1", Scenario: "push"})
	if err := os.MkdirAll(filepath.Join(s.Dir, projectDir, "src"), 0o700); err != nil {
		t.Fatal(err)
	}
	release := hold(t, filepath.Join(s.Dir, "tmp", "hoist-edit-1"))
	if err := s.remove(); err == nil {
		t.Fatal("remove should fail while a folder is held")
	}
	left, err := Open(s.Dir)
	if err != nil || !left.state.Removing || exists(filepath.Join(s.Dir, projectDir)) {
		t.Fatalf("left %+v, %v; project still there: %v", left, err, exists(filepath.Join(s.Dir, projectDir)))
	}

	kept := session(t, filepath.Join(parent, dirPrefix+"kept"), state{Hoist: "1", Scenario: "push"}).Dir // --keep, or running
	foreign := filepath.Join(parent, dirPrefix+"foreign")                                                // not ours
	if err := os.MkdirAll(filepath.Join(foreign, "data"), 0o700); err != nil {
		t.Fatal(err)
	}
	other := session(t, filepath.Join(parent, "other-1"), state{Hoist: "1", Removing: true}).Dir // another prefix
	file := filepath.Join(parent, dirPrefix+"file")
	if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}

	removeStale(parent)
	if !exists(filepath.Join(s.Dir, sessionFile)) {
		t.Error("while held, the session file must stay")
	}
	release()
	removeStale(parent)
	if exists(s.Dir) {
		t.Error("the next start should remove the stale folder")
	}
	for _, p := range []string{filepath.Join(kept, sessionFile), filepath.Join(foreign, "data"), filepath.Join(other, sessionFile), file} {
		if !exists(p) {
			t.Errorf("%s was removed", p)
		}
	}
}

func TestRemoveDeletesTheWholeFolder(t *testing.T) {
	t.Parallel()
	s := session(t, filepath.Join(t.TempDir(), dirPrefix+"1"), state{Hoist: "1"})
	if err := os.MkdirAll(filepath.Join(s.Dir, projectDir, "src"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := s.remove(); err != nil || exists(s.Dir) {
		t.Errorf("remove: %v, folder left: %v", err, exists(s.Dir))
	}
}
