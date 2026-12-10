package app

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"

	"github.com/rasalas/hoist/internal/meta"
	"github.com/rasalas/hoist/internal/remote"
	"github.com/rasalas/hoist/internal/ui/format"
)

// Ls lists a remote directory (hoist ls).
func (a *App) Ls(ctx context.Context, dir string, trust bool) error {
	s, err := a.LoadSession()
	if err != nil {
		return err
	}
	c, err := a.newConnector(s.Target, trust, true).dial(ctx)
	if err != nil {
		return Failure(err)
	}
	defer c.Close()
	dir = RemoteDir(s.Target.RemoteRoot, dir)
	entries, err := listLinks(ctx, c, dir)
	if err != nil {
		return failuref("list %s: %w", dir, err)
	}
	sortEntries(entries)
	a.emit(Listing{Entries: entries})
	return nil
}

// listLinks lists dir and, where the server can tell, where its links point.
func listLinks(ctx context.Context, c remote.Client, dir string) ([]remote.Entry, error) {
	es, err := c.List(ctx, dir)
	if err != nil {
		return nil, err
	}
	sc, ok := remote.AsShell(c)
	if !ok {
		return es, nil
	}
	for i, e := range es {
		if e.IsLink {
			if target, err := sc.ReadLink(ctx, e.Path); err == nil {
				es[i].LinkTarget = target
			}
		}
	}
	return es, nil
}

// sortEntries puts directories first, then sorts by name.
func sortEntries(es []remote.Entry) {
	sort.SliceStable(es, func(i, j int) bool {
		if es[i].IsDir != es[j].IsDir {
			return es[i].IsDir
		}
		return strings.ToLower(es[i].Name) < strings.ToLower(es[j].Name)
	})
}

// BrowseRemote runs the remote navigator (hoist browse).
func (a *App) BrowseRemote(ctx context.Context, dir string, trust bool) error {
	s, err := a.LoadSession()
	if err != nil {
		return err
	}
	t := s.Target
	a.header("browse", s)
	defer a.emit(Idle{})
	cn, err := a.connect(ctx, t, trust)
	if err != nil {
		return Failure(err)
	}
	c := cn.Client // redials after the server drops an idle session
	defer c.Close()
	a.emit(Idle{})
	a.targetCard(s, cn.status())
	local := t.LocalDir(s.Project.Root)
	start := RemoteDir(t.RemoteRoot, dir)
	if !strings.HasPrefix(start, "/") {
		start = path.Join(remote.Home(c), start)
	}
	root := t.RemoteRoot
	if !strings.HasPrefix(root, "/") {
		root = path.Join(remote.Home(c), root)
	}
	b := Browse{Pick: a.pickInput(ctx, s, c, PickFile, start)}
	b.LocalPath = func(remotePath string) string {
		rel, ok := remote.Rel(root, remotePath)
		if t.IsReleases() {
			rel, ok = releaseRel(root, remotePath)
		}
		if !ok {
			return ""
		}
		return a.RelPath(filepath.Join(local, filepath.FromSlash(rel)))
	}
	b.Download = func(e remote.Entry, dest string) (string, error) { return download(ctx, c, e, dest) }
	b.Edit = a.browseEdit(s, c)
	err = a.Ask.Browse(ctx, b)
	if err != nil && !errors.Is(err, ErrCancelled) {
		return Failure(err)
	}
	return nil
}

// releaseRel maps a path below current/ or releases/<id>/ to the project path it deploys.
func releaseRel(root, p string) (string, bool) {
	if rel, ok := remote.Rel(path.Join(root, meta.CurrentLink), p); ok {
		return rel, rel != "."
	}
	rel, ok := remote.Rel(path.Join(root, meta.ReleasesDir), p)
	if !ok {
		return "", false
	}
	_, rest, found := strings.Cut(rel, "/")
	return rest, found && rest != ""
}

// pickInput wires the navigator to a connected client; new folders go through the gate.
func (a *App) pickInput(ctx context.Context, s *Session, c remote.Client, mode PickMode, start string) Pick {
	t := s.Target
	return Pick{Mode: mode, Start: start, Target: t.Name, Live: t.IsLive(),
		List: func(dir string) ([]remote.Entry, error) { return listLinks(ctx, c, dir) },
		Mkdir: func(dir string) (string, error) {
			if t.IsReleases() {
				if _, _, err := editTarget(t, remote.Home(c), path.Join(dir, "x")); err != nil {
					return "", fmt.Errorf("%s is part of the release layout; hoist creates folders only in shared/ and outside %s", dir, t.RemoteRoot)
				}
			}
			return a.CreateFolder(ctx, s, c, dir)
		}}
}

// pickRemote lets the user choose a remote path, starting at the remote root
// (shared/ on a release target, when it exists).
func (a *App) pickRemote(ctx context.Context, s *Session, c remote.Client, mode PickMode) (string, error) {
	start := s.Target.RemoteRoot
	if sr := s.Target.SharedRoot(); sr != "" && mode == PickFile && rootExists(ctx, c, sr) {
		start = sr
	}
	if !strings.HasPrefix(start, "/") {
		start = path.Join(remote.Home(c), start)
	}
	in := a.pickInput(ctx, s, c, mode, start)
	in.Title = "Choose the file to edit"
	if mode == PickDir {
		in.Title = "Choose a folder"
	}
	p, err := a.Ask.Pick(ctx, in)
	// Release targets resolve absolute paths themselves (shared/ is not below current).
	if mode == PickFile && !s.Target.IsReleases() {
		return rootRel(c, s.Target.RemoteRoot, p), err
	}
	return p, err
}

// rootRel makes an absolute path below the remote root relative to it, also
// when remote_root is relative to the login folder, so hoist edit shows and
// maps it like a path from the working tree.
func rootRel(c remote.Client, root, p string) string {
	if !strings.HasPrefix(root, "/") {
		root = path.Join(remote.Home(c), root)
	}
	if root == "/" && len(p) > 1 && strings.HasPrefix(p, "/") {
		return p[1:]
	}
	if rel, ok := remote.Rel(root, p); ok && strings.HasPrefix(root, "/") {
		return rel
	}
	return p
}

// download copies a remote file, or a folder recursively, to dest.
func download(ctx context.Context, c remote.Client, e remote.Entry, dest string) (string, error) {
	dest = expandHome(dest)
	if _, err := os.Stat(dest); err == nil && !e.IsDir {
		return "", fmt.Errorf("%s exists; choose another name", dest)
	}
	files, total := 0, int64(0)
	var get func(e remote.Entry, dest string) error
	get = func(e remote.Entry, dest string) error {
		if e.IsDir {
			if err := os.MkdirAll(dest, 0o755); err != nil {
				return err
			}
			es, err := c.List(ctx, e.Path)
			if err != nil {
				return err
			}
			for _, child := range es {
				if err := get(child, filepath.Join(dest, child.Name)); err != nil {
					return err
				}
			}
			return nil
		}
		if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
			return err
		}
		tmp := dest + ".hoist-download"
		f, err := os.Create(tmp)
		if err != nil {
			return err
		}
		cw := &countWriter{w: f}
		err = c.Download(ctx, e.Path, cw, 0)
		if cerr := f.Close(); err == nil {
			err = cerr
		}
		if err != nil {
			_ = os.Remove(tmp)
			return fmt.Errorf("%s: %w", e.Path, err)
		}
		files++
		total += cw.n
		return os.Rename(tmp, dest)
	}
	if err := get(e, dest); err != nil {
		return "", err
	}
	return fmt.Sprintf("Downloaded %d %s (%s) to %s", files, plural(files, "file"), format.Size(total), dest), nil
}

type countWriter struct {
	w interface{ Write([]byte) (int, error) }
	n int64
}

func (c *countWriter) Write(p []byte) (int, error) {
	n, err := c.w.Write(p)
	c.n += int64(n)
	return n, err
}
