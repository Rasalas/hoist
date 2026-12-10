package deploy

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"sort"
	"strings"

	"github.com/rasalas/hoist/internal/meta"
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
	// VerifyOverlay: the server holds what the marker records as uploaded uncommitted (ADR 036).
	VerifyOverlay = "overlay"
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
		if meta.IsReserved(rel) {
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

// MatchesRecorded reports whether the server file holds what e records.
func MatchesRecorded(ctx context.Context, c remote.Client, remotePath string, e meta.OverlayFile) (bool, error) {
	if len(e.SHA256) != 64 {
		return false, nil
	}
	h := sha256.New()
	n := &countWriter{w: h}
	if err := c.Download(ctx, remotePath, n, e.Size+1); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return false, nil
		}
		return false, err
	}
	return n.n == e.Size && hexSum([32]byte(h.Sum(nil))) == e.SHA256, nil
}

// VerifySums compares wants below base with the server's sha256 tool in one
// command run in dir (the real folder behind base). ok is false when the
// server has no such tool; the caller compares the usual way then.
func VerifySums(ctx context.Context, c remote.Client, base, dir string, wants []Want) (out []Check, ok bool, err error) {
	sc, isShell := remote.AsShell(c)
	if !isShell {
		return nil, false, nil
	}
	tools, err := probe(ctx, sc)
	if err != nil || tools.Sum == "" {
		return nil, false, err
	}
	sums := map[string]string{}
	var absent []Want
	for _, w := range wants {
		if w.Absent {
			absent = append(absent, w)
			continue
		}
		rel, inBase := remote.Rel(base, w.Remote)
		if !inBase {
			return nil, false, nil
		}
		data, err := w.Content()
		if err != nil {
			return nil, true, err
		}
		sums[rel] = SumBytes(data)
	}
	var res bytes.Buffer
	if len(sums) > 0 {
		if _, err := sc.Exec(ctx, tools.Sum+" -c --quiet", remote.ExecOptions{Dir: dir, Stdin: bytes.NewReader(meta.FormatSums(sums)), Stdout: &res}); err != nil {
			return nil, true, fmt.Errorf("compare checksums in %s: %w", dir, err)
		}
	}
	failed := failedSums(&res)
	gone, err := Verify(ctx, c, absent, true, nil)
	if err != nil {
		return nil, true, err
	}
	byRemote := map[string]Check{}
	for _, ch := range gone {
		byRemote[ch.Remote] = ch
	}
	for _, w := range wants {
		if w.Absent {
			out = append(out, byRemote[w.Remote])
			continue
		}
		rel, _ := remote.Rel(base, w.Remote)
		ch := Check{Rel: w.Rel, Remote: w.Remote, LocalSize: w.Size, RemoteSize: w.Size, Status: VerifyOK}
		if missing, bad := failed[rel]; bad {
			ch.Status, ch.RemoteSize = VerifyDiffers, 0
			if e, err := c.Stat(ctx, w.Remote); err == nil && !e.IsDir && !missing {
				ch.RemoteSize = e.Size
			} else {
				ch.Status = VerifyMissing
			}
		}
		out = append(out, ch)
	}
	return out, true, nil
}
