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
	"sync"
	"sync/atomic"

	"github.com/rasalas/hoist/internal/eol"
	"github.com/rasalas/hoist/internal/meta"
	"github.com/rasalas/hoist/internal/remote"
)

// Want is a file the server should have, or must not have when Absent.
type Want struct {
	Rel    string
	Remote string
	Absent bool
	Size   int64
	// Content returns the expected bytes; it is not called for missing files.
	// Without it a size difference is final.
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
	// VerifyLineEndings: text that differs only in line endings (ADR 054).
	VerifyLineEndings = "line-endings"
	// VerifyIgnored: from git, ignored by the target and still on the server (ADR 055).
	VerifyIgnored = "ignored"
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
	// LocalEOL and RemoteEOL name the line endings (LF, CRLF, mixed) of a VerifyLineEndings file.
	LocalEOL  string `json:"local_eol,omitempty"`
	RemoteEOL string `json:"remote_eol,omitempty"`
	// MaybeLineEndings is set when line endings alone could explain the size
	// of a VerifyDiffers file whose content was not compared (Fast).
	MaybeLineEndings bool `json:"maybe_line_endings,omitempty"`
	// Gone is set when the current commit no longer has a VerifyIgnored file.
	Gone bool `json:"gone,omitempty"`
}

// VerifyOptions tune Verify.
type VerifyOptions struct {
	// Fast compares sizes only.
	Fast bool
	// Exact reports files that differ only in line endings as VerifyDiffers.
	Exact bool
	// Jobs is how many connections list and download at once; Dial opens
	// the ones besides c. Without Dial, Jobs is 1.
	Jobs int
	Dial func(ctx context.Context) (remote.Client, error)
	// Warn reports that fewer connections than Jobs could be opened.
	Warn func(string)
	// Progress counts the files decided so far; calls never overlap.
	Progress func(done, total int)
	// Between runs before each step on c (lock renewal), never during one.
	Between func()
}

// Verify compares the server with wants. Each directory is listed once;
// files of equal size, and of a size that other line endings would explain,
// are downloaded and hashed unless o.Fast is set. Checks are in the order of wants.
func Verify(ctx context.Context, c remote.Client, wants []Want, o VerifyOptions) ([]Check, error) {
	total := len(wants)
	var mu sync.Mutex
	done := 0
	decided := func(n int) {
		mu.Lock()
		defer mu.Unlock()
		done += n
		if o.Progress != nil {
			o.Progress(done, total)
		}
	}
	decided(0)
	p := &pool{main: c, dial: o.Dial, jobs: o.Jobs, warn: o.Warn, between: o.Between}
	defer p.close()

	byDir := map[string][]int{}
	var dirs []string
	for i, w := range wants {
		d := path.Dir(w.Remote)
		if _, ok := byDir[d]; !ok {
			dirs = append(dirs, d)
		}
		byDir[d] = append(byDir[d], i)
	}
	out := make([]Check, len(wants))
	var need []int  // compare contents
	var other []int // another size: line endings may explain it
	err := p.each(ctx, len(dirs), func(ctx context.Context, cl remote.Client, k int) error {
		list, err := cl.List(ctx, dirs[k])
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		ents := make(map[string]remote.Entry, len(list))
		for _, e := range list {
			ents[e.Name] = e
		}
		n := 0
		mu.Lock()
		for _, i := range byDir[dirs[k]] {
			w := wants[i]
			e, exists := ents[path.Base(w.Remote)]
			exists = exists && !e.IsDir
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
				if !o.Exact && w.Content != nil {
					other = append(other, i)
					n--
				}
			case o.Fast:
				ch.SizeOnly = true
			default:
				need = append(need, i)
				n--
			}
			out[i] = ch
			n++
		}
		mu.Unlock()
		decided(n)
		return nil
	})
	if err != nil {
		return nil, err
	}
	for _, i := range other {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		fits, err := fitsLineEndings(wants[i], out[i].RemoteSize)
		if err != nil {
			return nil, err
		}
		if fits && !o.Fast {
			need = append(need, i)
			continue
		}
		out[i].MaybeLineEndings = fits
		decided(1)
	}
	sort.Ints(need) // download in the order of wants
	err = p.each(ctx, len(need), func(ctx context.Context, cl remote.Client, k int) error {
		i := need[k]
		if err := compareContent(ctx, cl, wants[i], &out[i], o.Exact); err != nil {
			return err
		}
		decided(1)
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// pool runs steps over the main client and up to jobs-1 more connections,
// opened on first use and kept until close.
type pool struct {
	main    remote.Client
	dial    func(ctx context.Context) (remote.Client, error)
	jobs    int
	warn    func(string)
	between func()

	mu     sync.Mutex
	opened []remote.Client
	idle   []remote.Client
	noMore bool // a dial failed; work with what is open
}

// acquire hands out an idle extra connection or dials one; nil when no more may be opened.
func (p *pool) acquire(ctx context.Context) remote.Client {
	p.mu.Lock()
	defer p.mu.Unlock()
	if k := len(p.idle); k > 0 {
		c := p.idle[k-1]
		p.idle = p.idle[:k-1]
		return c
	}
	if p.noMore || p.dial == nil || len(p.opened) >= p.jobs-1 || ctx.Err() != nil {
		return nil
	}
	c, err := p.dial(ctx)
	if err != nil {
		p.noMore = true
		if p.warn != nil && ctx.Err() == nil {
			p.warn(fmt.Sprintf("could not open more connections (%v); continuing with %d", err, len(p.opened)+1))
		}
		return nil
	}
	p.opened = append(p.opened, c)
	return c
}

func (p *pool) release(c remote.Client) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.idle = append(p.idle, c)
}

// each runs fn for 0..n-1 spread over the connections and returns the
// first error; the other workers stop after their current step.
func (p *pool) each(ctx context.Context, n int, fn func(ctx context.Context, c remote.Client, i int) error) error {
	if n == 0 {
		return nil
	}
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	var next atomic.Int64
	var wg sync.WaitGroup
	var once sync.Once
	var first error
	work := func(c remote.Client, main bool) {
		defer wg.Done()
		for {
			i := int(next.Add(1)) - 1
			if i >= n || ctx.Err() != nil {
				return
			}
			if main && p.between != nil {
				p.between()
			}
			if err := fn(ctx, c, i); err != nil {
				once.Do(func() { first = err; cancel(err) })
				return
			}
		}
	}
	workers := max(1, min(p.jobs, n))
	if p.dial == nil {
		workers = 1
	}
	wg.Add(workers)
	go work(p.main, true)
	for w := 1; w < workers; w++ {
		go func() {
			var c remote.Client
			if next.Load() < int64(n) {
				c = p.acquire(ctx)
			}
			if c == nil {
				wg.Done()
				return
			}
			defer p.release(c)
			work(c, false)
		}()
	}
	wg.Wait()
	if first == nil {
		return ctx.Err()
	}
	return first
}

func (p *pool) close() {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, c := range p.opened {
		_ = c.Close()
	}
	p.opened, p.idle = nil, nil
}

// fitsLineEndings reports whether other line endings alone could give w that size.
func fitsLineEndings(w Want, size int64) (bool, error) {
	want, err := w.Content()
	if err != nil {
		return false, err
	}
	return eol.Of(want).Fits(size), nil
}

// compareContent downloads a server file and decides ch.
func compareContent(ctx context.Context, c remote.Client, w Want, ch *Check, exact bool) error {
	want, err := w.Content()
	if err != nil {
		return err
	}
	h := eol.NewHasher()
	if err := c.Download(ctx, w.Remote, h, max(w.Size, ch.RemoteSize)+1); err != nil {
		return err
	}
	have := h.Digest()
	if have.Size == int64(len(want)) && have.Sum == sha256.Sum256(want) {
		ch.Status = VerifyOK
		return nil
	}
	ch.Status = VerifyDiffers
	if local := eol.Of(want); !exact && local.Same(have) {
		ch.Status, ch.RemoteSize = VerifyLineEndings, have.Size
		ch.LocalEOL, ch.RemoteEOL = local.Style(), have.Style()
	}
	return nil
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
// server has no such tool; the caller compares the usual way then. start
// runs once the tool is known to be there. Files with another checksum are
// downloaded when line endings could explain their size, unless fast.
func VerifySums(ctx context.Context, c remote.Client, base, dir string, wants []Want, fast bool, start func()) (out []Check, ok bool, err error) {
	sc, isShell := remote.AsShell(c)
	if !isShell {
		return nil, false, nil
	}
	tools, err := probe(ctx, sc)
	if err != nil || tools.Sum == "" {
		return nil, false, err
	}
	for _, w := range wants {
		if _, inBase := remote.Rel(base, w.Remote); !inBase && !w.Absent {
			return nil, false, nil
		}
	}
	if start != nil {
		start()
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
	gone, err := Verify(ctx, c, absent, VerifyOptions{Fast: true})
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
				fits, err := fitsLineEndings(w, e.Size)
				if err != nil {
					return nil, true, err
				}
				if ch.MaybeLineEndings = fits && fast; fits && !fast {
					if err := compareContent(ctx, c, w, &ch, false); err != nil {
						return nil, true, err
					}
				}
			} else {
				ch.Status = VerifyMissing
			}
		}
		out = append(out, ch)
	}
	return out, true, nil
}
