// Package build prepares the content of a release on this machine: a clean
// checkout of a commit in hoist's cache folder, the working-tree files a
// push overlays, and the caches build tasks keep between runs (ADR 038).
package build

import (
	"archive/tar"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"

	"github.com/rasalas/hoist/internal/private"
)

// Workspace is one run's checkout below <cache>/<repo>/work/.
type Workspace struct {
	// Root is the checkout; it mirrors the repository's top folder.
	Root string
	// Unlinked are the symlinks (slash paths) the checkout could not create:
	// Windows without the symlink privilege.
	Unlinked []string
	base     string // <cache>/<repo>
}

// repoKey names a repository's folder in the cache.
func repoKey(repoRoot string) string {
	sum := sha256.Sum256([]byte(filepath.Clean(repoRoot)))
	return filepath.Base(repoRoot) + "-" + hex.EncodeToString(sum[:6])
}

// staleAfter is when a work folder left by a killed run is removed.
const staleAfter = 24 * time.Hour

// Open creates an empty work folder for repoRoot below cacheDir and removes
// work folders that crashed runs left behind.
func Open(cacheDir, repoRoot, runID string, now time.Time) (*Workspace, error) {
	base := filepath.Join(cacheDir, repoKey(repoRoot))
	work := filepath.Join(base, "work")
	if err := private.MkdirAll(work); err != nil {
		return nil, err
	}
	_ = private.Ensure(cacheDir)
	if es, err := os.ReadDir(work); err == nil {
		for _, e := range es {
			if fi, err := e.Info(); err == nil && now.Sub(fi.ModTime()) > staleAfter {
				_ = os.RemoveAll(filepath.Join(work, e.Name()))
			}
		}
	}
	root := filepath.Join(work, runID)
	if err := private.Mkdir(root); err != nil {
		return nil, err
	}
	return &Workspace{Root: root, base: base}, nil
}

// Close removes the checkout.
func (w *Workspace) Close() error {
	if w == nil || w.Root == "" {
		return nil
	}
	err := os.RemoveAll(w.Root)
	w.Root = ""
	return err
}

// Extract unpacks a tar stream (git archive) into the checkout. Entries
// that would land outside it are refused.
func (w *Workspace) Extract(r io.Reader) error {
	tr := tar.NewReader(r)
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("read archive: %w", err)
		}
		name := path.Clean(h.Name)
		if h.Typeflag == tar.TypeXGlobalHeader || name == "." {
			continue
		}
		if path.IsAbs(name) || name == ".." || strings.HasPrefix(name, "../") {
			return fmt.Errorf("archive entry %q leaves the checkout", h.Name)
		}
		dest := filepath.Join(w.Root, filepath.FromSlash(name))
		switch h.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(dest, 0o755); err != nil {
				return err
			}
		case tar.TypeReg:
			if err := writeFile(dest, tr, fs.FileMode(h.Mode)&0o777); err != nil {
				return err
			}
		case tar.TypeSymlink:
			if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
				return err
			}
			if err := os.Symlink(h.Linkname, dest); err != nil {
				if !noSymlinks(err) {
					return err
				}
				w.Unlinked = append(w.Unlinked, name)
			}
		}
	}
}

func writeFile(dest string, r io.Reader, mode fs.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		return err
	}
	if mode == 0 {
		mode = 0o644
	}
	f, err := os.OpenFile(dest, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, mode)
	if err != nil {
		return err
	}
	if _, err := io.Copy(f, r); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

// Overlay copies the working-tree files of rels (relative to repoRoot) over
// the checkout; a path missing from the working tree is removed from it.
func (w *Workspace) Overlay(repoRoot string, rels []string) error {
	for _, rel := range rels {
		if !fs.ValidPath(rel) {
			return fmt.Errorf("overlay path %q leaves the repository", rel)
		}
		src := filepath.Join(repoRoot, filepath.FromSlash(rel))
		dest := filepath.Join(w.Root, filepath.FromSlash(rel))
		fi, err := os.Lstat(src)
		switch {
		case errors.Is(err, fs.ErrNotExist):
			if err := os.Remove(dest); err != nil && !errors.Is(err, fs.ErrNotExist) {
				return err
			}
			continue
		case err != nil:
			return err
		case !fi.Mode().IsRegular():
			continue
		}
		f, err := os.Open(src)
		if err != nil {
			return err
		}
		err = writeFile(dest, f, fi.Mode().Perm())
		f.Close()
		if err != nil {
			return err
		}
	}
	return nil
}

// Path maps a path of the repository to the checkout.
func (w *Workspace) Path(repoRoot, abs string) (string, bool) {
	rel, err := filepath.Rel(repoRoot, abs)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", false
	}
	return filepath.Join(w.Root, rel), true
}

// CacheEnv points Composer and npm at caches below the repository's cache
// folder, unless env already sets them.
func (w *Workspace) CacheEnv(env func(string) string) map[string]string {
	out := map[string]string{}
	for k, dir := range map[string]string{"COMPOSER_CACHE_DIR": "composer", "npm_config_cache": "npm"} {
		if env(k) == "" {
			out[k] = filepath.Join(w.base, "cache", dir)
		}
	}
	return out
}

// cacheDir is where build.cache folders of target stay between builds.
func (w *Workspace) cacheDir(target, rel string) string {
	return filepath.Join(w.base, "keep", target, filepath.FromSlash(rel))
}

// RestoreCaches moves the kept folders (build.cache, relative to dir) into
// the checkout before the build.
func (w *Workspace) RestoreCaches(target, dir string, rels []string) error {
	for _, rel := range rels {
		src := w.cacheDir(target, rel)
		if _, err := os.Stat(src); err != nil {
			continue
		}
		dest := filepath.Join(dir, filepath.FromSlash(rel))
		if err := os.RemoveAll(dest); err != nil {
			return err
		}
		if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
			return err
		}
		if err := os.Rename(src, dest); err != nil {
			return err
		}
	}
	return nil
}

// SaveCaches moves the build.cache folders back out of the checkout. It runs
// after the release content was read, also after a failed build.
func (w *Workspace) SaveCaches(target, dir string, rels []string) error {
	var errs []error
	for _, rel := range rels {
		src := filepath.Join(dir, filepath.FromSlash(rel))
		if fi, err := os.Stat(src); err != nil || !fi.IsDir() {
			continue
		}
		dest := w.cacheDir(target, rel)
		if err := os.RemoveAll(dest); err != nil {
			errs = append(errs, err)
			continue
		}
		if err := private.MkdirAll(filepath.Dir(dest)); err != nil {
			errs = append(errs, err)
			continue
		}
		errs = append(errs, os.Rename(src, dest))
	}
	return errors.Join(errs...)
}

// DropCaches removes the kept folders of target (--no-cache).
func (w *Workspace) DropCaches(target string) error {
	return os.RemoveAll(filepath.Join(w.base, "keep", target))
}

// Checkout extracts rev of the repository with archive into a new workspace.
func Checkout(ctx context.Context, cacheDir, repoRoot, runID, rev string, now time.Time, archive func(context.Context, string, io.Writer) error) (*Workspace, error) {
	w, err := Open(cacheDir, repoRoot, runID, now)
	if err != nil {
		return nil, err
	}
	pr, pw := io.Pipe()
	done := make(chan error, 1)
	go func() {
		err := archive(ctx, rev, pw)
		pw.CloseWithError(err)
		done <- err
	}()
	err = w.Extract(pr)
	if err == nil {
		_, err = io.Copy(io.Discard, pr) // the record padding after the end marker
	}
	pr.CloseWithError(err)
	if aerr := <-done; err == nil {
		err = aerr
	}
	if err != nil {
		w.Close()
		return nil, err
	}
	return w, nil
}
