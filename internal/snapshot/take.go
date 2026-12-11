package snapshot

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/rasalas/hoist/internal/casefold"
	"github.com/rasalas/hoist/internal/meta"
	"github.com/rasalas/hoist/internal/private"
	"github.com/rasalas/hoist/internal/remote"
)

// Options control a snapshot run.
type Options struct {
	Paths []string // relative to the remote root; empty means everything
	// Skip leaves out paths (relative to the remote root), e.g. --exclude patterns.
	Skip func(rel string, isDir bool) bool
	Jobs int
	// Dial opens the extra connections for Jobs > 1.
	Dial func(ctx context.Context) (remote.Client, error)
	// Base is an earlier snapshot folder whose unchanged files are reused.
	Base     *Manifest
	BaseDir  string
	Progress func(Progress)
	Warn     func(string)
}

// Progress reports a running snapshot.
type Progress struct {
	Listing           bool // still listing; only Total and TotalBytes are set
	Done, Total       int
	Linked            int
	Failed            int
	Bytes, TotalBytes int64
	Current           string // file that just finished
	Err               error  // why Current failed
	Workers           int
}

// Entry is a remote file found by Scan.
type Entry struct {
	remote.Entry
	Rel string
}

// Scan lists the files below paths (all of root when empty). Directories
// named .hoist, hoist's temp files and symlinks are left out; errors for
// single folders are collected so the rest can still be copied.
func Scan(ctx context.Context, c remote.Client, root string, paths []string, skip func(string, bool) bool, found func(n int, bytes int64)) (files []Entry, symlinks []string, errs []error) {
	if skip == nil {
		skip = func(string, bool) bool { return false }
	}
	if found == nil {
		found = func(int, int64) {}
	}
	var total int64
	rel := func(p string) string {
		if r, ok := remote.Rel(root, p); ok {
			return r
		}
		return p
	}
	add := func(e remote.Entry) {
		files = append(files, Entry{Entry: e, Rel: rel(e.Path)})
		total += e.Size
		found(len(files), total)
	}
	var walk func(dir string)
	walk = func(dir string) {
		if ctx.Err() != nil {
			return
		}
		ents, err := c.List(ctx, dir)
		if err != nil {
			errs = append(errs, fmt.Errorf("list %s: %w", dir, err))
			return
		}
		for _, e := range ents {
			r := rel(e.Path)
			switch {
			case e.IsLink:
				symlinks = append(symlinks, r)
			case meta.IsReserved(r):
			case e.IsDir:
				if !skip(r, true) {
					walk(e.Path)
				}
			case !skip(r, false):
				add(e)
			}
		}
	}
	top := remote.Join(root, ".")
	if len(paths) == 0 {
		walk(top)
	}
	for _, p := range paths {
		rp := remote.Join(root, p)
		e, err := c.Stat(ctx, rp)
		switch {
		case err != nil:
			errs = append(errs, fmt.Errorf("%s: %w", p, err))
		case e.IsDir:
			walk(rp)
		default:
			e.Path, e.Name = rp, path.Base(rp)
			add(e)
		}
	}
	sort.Slice(files, func(i, j int) bool { return files[i].Rel < files[j].Rel })
	return files, symlinks, errs
}

type fetched struct {
	f      File
	err    error
	linked bool
}

// Take copies files into dir/files and records them in m, which is saved
// before and after. m.Complete is set when every file arrived.
func Take(ctx context.Context, c remote.Client, dir string, m *Manifest, files []Entry, opt Options) error {
	progress := opt.Progress
	if progress == nil {
		progress = func(Progress) {}
	}
	warn := opt.Warn
	if warn == nil {
		warn = func(string) {}
	}
	if opt.Base != nil {
		m.Base = opt.Base.ID
	}
	m.Files = []File{}
	if err := Save(dir, m); err != nil {
		return err
	}
	rels := make([]string, len(files))
	for i, e := range files {
		rels[i] = e.Rel
	}
	names := casefold.Names(rels)
	jobs := make(chan int)
	results := make(chan fetched)
	n := max(1, min(opt.Jobs, len(files)))
	var wg sync.WaitGroup
	var warnOnce sync.Once
	workers := make(chan int, n)
	for w := range n {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			cl := c
			if w > 0 {
				var err error
				if opt.Dial == nil {
					return
				}
				if cl, err = opt.Dial(ctx); err != nil {
					warnOnce.Do(func() { warn(fmt.Sprintf("could not open more connections (%v); continuing with fewer", err)) })
					return
				}
				defer cl.Close()
			}
			workers <- w
			for i := range jobs {
				results <- fetch(context.WithoutCancel(ctx), cl, files[i], names[i], dir, opt) // a started copy finishes
			}
		}(w)
	}
	go func() {
		defer close(jobs)
		for i := range files {
			select {
			case jobs <- i:
			case <-ctx.Done():
				return
			}
		}
	}()
	go func() { wg.Wait(); close(results) }()

	p := Progress{Total: len(files)}
	for _, f := range files {
		p.TotalBytes += f.Size
	}
	for r := range results {
		p.Workers = len(workers)
		p.Done++
		p.Current, p.Err = r.f.Path, r.err
		if r.err != nil {
			p.Failed++
			m.Errors = append(m.Errors, r.err.Error())
		} else {
			m.Files = append(m.Files, r.f)
			p.Bytes += r.f.Size
			if r.linked {
				p.Linked++
			}
		}
		progress(p)
	}
	sort.Slice(m.Files, func(i, j int) bool { return m.Files[i].Path < m.Files[j].Path })
	m.FinishedAt = time.Now().UTC().Truncate(time.Second)
	if ctx.Err() != nil {
		m.Errors = append(m.Errors, "interrupted: "+ctx.Err().Error())
	}
	m.Complete = len(m.Errors) == 0 && len(m.Files) == len(files)
	return Save(dir, m)
}

func fetch(ctx context.Context, c remote.Client, e Entry, stored, dir string, opt Options) fetched {
	f := File{Path: e.Rel, Size: e.Size}
	if strings.HasPrefix(stored, "case/") {
		f.Stored = stored
	}
	if !e.ModTime.IsZero() {
		f.ModTime = e.ModTime.UTC()
	}
	if e.Mode != 0 {
		f.Mode = fmt.Sprintf("%04o", e.Mode.Perm())
	}
	dst := f.Local(dir)
	if err := private.MkdirAll(filepath.Dir(dst)); err != nil {
		return fetched{f: f, err: err}
	}
	if b := opt.Base; b != nil && !f.ModTime.IsZero() {
		if bf, ok := b.File(e.Rel); ok && bf.Size == f.Size && bf.ModTime.Equal(f.ModTime) && bf.SHA256 != "" {
			if linkOrCopy(bf.Local(opt.BaseDir), dst) == nil {
				f.SHA256, f.Linked = bf.SHA256, true
				return fetched{f: f, linked: true}
			}
		}
	}
	size, sum, err := download(ctx, c, e.Path, dst)
	if err != nil {
		return fetched{f: f, err: fmt.Errorf("%s: %w", e.Rel, err)}
	}
	f.Size, f.SHA256 = size, sum
	return fetched{f: f}
}

func download(ctx context.Context, c remote.Client, remotePath, dst string) (int64, string, error) {
	tmp := dst + ".part"
	out, err := private.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_TRUNC)
	if err != nil {
		return 0, "", err
	}
	h := sha256.New()
	cw := &counter{h: h, w: out}
	err = c.Download(ctx, remotePath, cw, 0)
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(tmp, dst)
	}
	if err != nil {
		_ = os.Remove(tmp)
		return 0, "", err
	}
	return cw.n, hex.EncodeToString(h.Sum(nil)), nil
}

type counter struct {
	h hash.Hash
	w io.Writer
	n int64
}

func (c *counter) Write(p []byte) (int, error) {
	n, err := c.w.Write(p)
	c.h.Write(p[:n])
	c.n += int64(n)
	return n, err
}

// linkOrCopy hard-links src to dst, or copies it when linking is not possible
// (another volume, a file system without hard links).
func linkOrCopy(src, dst string) error {
	if err := os.Link(src, dst); err == nil {
		return nil
	} else if errors.Is(err, fs.ErrNotExist) {
		return err
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := private.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL)
	if err != nil {
		return err
	}
	_, err = io.Copy(out, in)
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		_ = os.Remove(dst)
	}
	return err
}
