package deploy

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"io/fs"
	"path"
	"sort"
	"strings"

	"github.com/rasalas/hoist/internal/config"
	"github.com/rasalas/hoist/internal/remote"
)

// Want is a file the server should have, or must not have when Absent.
type Want struct {
	Rel    string
	Remote string
	Absent bool
	Size   int64
	// Content returns the expected bytes; it is only called for files whose
	// remote size matches.
	Content func() ([]byte, error)
}

// Verdicts of a verify run.
const (
	VerifyOK         = "ok"
	VerifyMissing    = "missing"
	VerifyDiffers    = "differs"
	VerifyUnexpected = "unexpected" // should have been deleted
	VerifyExtra      = "extra"      // only on the server
)

// Check is the verdict for one file.
type Check struct {
	Rel        string `json:"path"`
	Remote     string `json:"remote"`
	Status     string `json:"status"`
	LocalSize  int64  `json:"local_size"`
	RemoteSize int64  `json:"remote_size"`
	// SizeOnly is set when the sizes matched and the content was not compared.
	SizeOnly bool `json:"size_only,omitempty"`
}

// Verify compares the server with wants. Each directory is listed once; files
// of equal size are downloaded and hashed unless fast is set.
func Verify(ctx context.Context, c remote.Client, wants []Want, fast bool, progress func(done, total int)) ([]Check, error) {
	if progress == nil {
		progress = func(int, int) {}
	}
	listings := map[string]map[string]remote.Entry{}
	lookup := func(p string) (remote.Entry, bool, error) {
		dir := path.Dir(p)
		ents, ok := listings[dir]
		if !ok {
			list, err := c.List(ctx, dir)
			if err != nil && !errors.Is(err, fs.ErrNotExist) {
				return remote.Entry{}, false, err
			}
			ents = map[string]remote.Entry{}
			for _, e := range list {
				ents[e.Name] = e
			}
			listings[dir] = ents
		}
		e, ok := ents[path.Base(p)]
		return e, ok && !e.IsDir, nil
	}
	out := make([]Check, 0, len(wants))
	for i, w := range wants {
		if err := ctx.Err(); err != nil {
			return out, err
		}
		progress(i, len(wants))
		e, exists, err := lookup(w.Remote)
		if err != nil {
			return out, err
		}
		ch := Check{Rel: w.Rel, Remote: w.Remote, LocalSize: w.Size, RemoteSize: e.Size, Status: VerifyOK}
		switch {
		case w.Absent:
			ch.LocalSize = 0
			if exists {
				ch.Status = VerifyUnexpected
			}
		case !exists:
			ch.Status = VerifyMissing
		case e.Size != w.Size:
			ch.Status = VerifyDiffers
		case fast:
			ch.SizeOnly = true
		default:
			same, err := sameContent(ctx, c, w)
			if err != nil {
				return out, err
			}
			if !same {
				ch.Status = VerifyDiffers
			}
		}
		out = append(out, ch)
	}
	progress(len(wants), len(wants))
	return out, nil
}

func sameContent(ctx context.Context, c remote.Client, w Want) (bool, error) {
	want, err := w.Content()
	if err != nil {
		return false, err
	}
	h := sha256.New()
	if err := c.Download(ctx, w.Remote, h, w.Size+1); err != nil {
		return false, err
	}
	sum := sha256.Sum256(want)
	return bytes.Equal(h.Sum(nil), sum[:]), nil
}

// Extra walks dir below root and returns server files that are neither
// wanted nor skipped. skip gets paths relative to root.
func Extra(ctx context.Context, c remote.Client, root, dir string, known map[string]bool, skip func(rel string, isDir bool) bool) ([]Check, error) {
	var out []Check
	err := remote.Walk(ctx, c, dir, func(e remote.Entry) error {
		rel := strings.TrimPrefix(strings.TrimPrefix(e.Path, strings.TrimSuffix(root, "/")), "/")
		if rel == config.Dir || remote.IsLeftover(e.Name) {
			if e.IsDir {
				return remote.ErrSkipDir
			}
			return nil
		}
		if skip(rel, e.IsDir) {
			if e.IsDir {
				return remote.ErrSkipDir
			}
			return nil
		}
		if !e.IsDir && !known[e.Path] {
			out = append(out, Check{Rel: rel, Remote: e.Path, Status: VerifyExtra, RemoteSize: e.Size})
		}
		return nil
	})
	sort.Slice(out, func(i, j int) bool { return out[i].Rel < out[j].Rel })
	return out, err
}

// FindLeftovers walks dir and returns temp and .bak files of interrupted
// runs. skip gets paths relative to root; .hoist/ is always searched.
func FindLeftovers(ctx context.Context, c remote.Client, root, dir string, skip func(rel string, isDir bool) bool) ([]remote.Entry, error) {
	var out []remote.Entry
	err := remote.Walk(ctx, c, dir, func(e remote.Entry) error {
		rel := strings.TrimPrefix(strings.TrimPrefix(e.Path, strings.TrimSuffix(root, "/")), "/")
		if e.IsDir {
			if rel != config.Dir && skip(rel, true) {
				return remote.ErrSkipDir
			}
			return nil
		}
		if remote.IsLeftover(e.Name) {
			out = append(out, e)
		}
		return nil
	})
	sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	return out, err
}
