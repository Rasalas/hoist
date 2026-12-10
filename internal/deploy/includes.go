package deploy

import (
	"context"
	"encoding/hex"
	"errors"
	"io/fs"
	"path"
	"sort"
	"time"

	"github.com/rasalas/hoist/internal/gitdiff"
	"github.com/rasalas/hoist/internal/meta"
	"github.com/rasalas/hoist/internal/remote"
)

// LocalInclude is an include file with its local content hash.
type LocalInclude struct {
	Item Item
	Sum  [32]byte
}

// IncludeCheck is what CompareIncludes found (ADR 029).
type IncludeCheck struct {
	Uploads   []Item // missing, changed, or not trusted on the server
	Deletes   []Item // recorded in the manifest, gone locally
	Unchanged int    // match the manifest and were not uploaded
	Listed    int    // folders listed for the tamper check
	Tampered  []string
}

// tamperSlack absorbs listings that report times to the minute.
const tamperSlack = time.Minute

// CompareIncludes compares local include files with the server's include
// manifest without downloading anything. Folders whose tree hash matches
// the manifest are skipped unlisted. In other folders, files that differ
// from the manifest are uploaded, and files that match it are trusted only
// if the folder's listing shows the size and time the manifest recorded.
// Recorded files for which gone reports true become delete candidates.
// man covers the same paths as local (the caller filters both).
func CompareIncludes(ctx context.Context, c remote.Client, root string, local []LocalInclude, man *meta.Includes, gone func(rel string) bool) (IncludeCheck, error) {
	var out IncludeCheck
	loc := map[string]LocalInclude{}
	locSums := map[string]string{}
	for _, l := range local {
		loc[l.Item.Rel] = l
		locSums[l.Item.Rel] = hex.EncodeToString(l.Sum[:])
	}
	manSums := map[string]string{}
	for p, e := range man.Files {
		manSums[p] = e.SHA256
	}
	lt, mt := meta.TreeHashes(locSums), meta.TreeHashes(manSums)

	files := map[string][]string{} // folder → file names, local and recorded
	sub := map[string]map[string]bool{}
	addPath := func(p string) {
		d := path.Dir(p)
		files[d] = append(files[d], p)
		for ; d != "."; d = path.Dir(d) {
			parent := path.Dir(d)
			if sub[parent] == nil {
				sub[parent] = map[string]bool{}
			}
			sub[parent][d] = true
		}
	}
	for p := range locSums {
		addPath(p)
	}
	for p := range manSums {
		if _, ok := locSums[p]; !ok {
			addPath(p)
		}
	}

	var visit func(dir string) error
	visit = func(dir string) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if h, ok := lt[dir]; ok && h == mt[dir] {
			out.Unchanged += countBelow(locSums, dir)
			return nil
		}
		names := files[dir]
		sort.Strings(names)
		var trusted []string // match the manifest; need the listing
		for _, p := range names {
			l, isLocal := loc[p]
			e, recorded := man.Files[p]
			switch {
			case !isLocal:
				if gone(p) {
					out.Deletes = append(out.Deletes, Item{Op: Delete, Kind: gitdiff.Deleted, Rel: p, Remote: remote.Join(root, p), Include: true})
				}
			case recorded && e.SHA256 == locSums[p]:
				trusted = append(trusted, p)
			default:
				it := l.Item
				it.Kind = gitdiff.Modified
				if !recorded {
					it.Kind = gitdiff.Added
				}
				out.Uploads = append(out.Uploads, it)
			}
		}
		if len(trusted) > 0 {
			listed, err := listNames(ctx, c, remote.Join(root, dir))
			if err != nil {
				return err
			}
			out.Listed++
			for _, p := range trusted {
				e := man.Files[p]
				se, ok := listed[path.Base(p)]
				if ok && se.Size == e.Size && (e.ModTime.IsZero() || se.ModTime.IsZero() || !se.ModTime.After(e.ModTime.Add(tamperSlack))) {
					out.Unchanged++
					continue
				}
				out.Tampered = append(out.Tampered, p)
				it := loc[p].Item
				it.Kind = gitdiff.Modified
				out.Uploads = append(out.Uploads, it)
			}
		}
		dirs := make([]string, 0, len(sub[dir]))
		for d := range sub[dir] {
			dirs = append(dirs, d)
		}
		sort.Strings(dirs)
		for _, d := range dirs {
			if err := visit(d); err != nil {
				return err
			}
		}
		return nil
	}
	if err := visit("."); err != nil {
		return out, err
	}
	sort.Slice(out.Uploads, func(i, j int) bool { return out.Uploads[i].Rel < out.Uploads[j].Rel })
	sort.Slice(out.Deletes, func(i, j int) bool { return out.Deletes[i].Rel < out.Deletes[j].Rel })
	return out, nil
}

func countBelow(sums map[string]string, dir string) int {
	if dir == "." {
		return len(sums)
	}
	n := 0
	for p := range sums {
		if len(p) > len(dir) && p[:len(dir)] == dir && p[len(dir)] == '/' {
			n++
		}
	}
	return n
}

// listNames lists dir by file name; a missing folder lists as empty.
func listNames(ctx context.Context, c remote.Client, dir string) (map[string]remote.Entry, error) {
	es, err := c.List(ctx, dir)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	out := map[string]remote.Entry{}
	for _, e := range es {
		if !e.IsDir {
			out[e.Name] = e
		}
	}
	return out, nil
}

// ExpectRecorded expects what the include manifest recorded for a file.
func ExpectRecorded(e meta.IncludeEntry) Expect {
	var sum [32]byte
	if b, err := hex.DecodeString(e.SHA256); err == nil && len(b) == len(sum) {
		copy(sum[:], b)
	}
	return Expect{Known: true, Exists: true, Size: e.Size, Sum: sum, Since: "hoist uploaded it"}
}

// includeKey is a remote path as the include manifest names it.
func includeKey(root, remotePath string) (string, bool) {
	rel, ok := remote.Rel(root, remotePath)
	if !ok || meta.IsReserved(rel) {
		return "", false
	}
	return rel, true
}

// newIncludes is the manifest after a run: prev with the files the run
// touched. Uploaded or deleted paths are recorded when they are include
// files or were recorded before; identical include files are recorded too.
// changed is false when the run leaves the manifest as it was.
func (r *runner) newIncludes() (*meta.Includes, bool) {
	job := r.job
	prev := job.Includes
	next := prev.Clone()
	if next == nil {
		next = meta.NewIncludes()
	}
	changed := false
	recorded := func(key string) bool {
		if prev == nil {
			return false
		}
		_, ok := prev.Files[key]
		return ok
	}
	dirs := map[string]bool{}
	for _, res := range r.results {
		it := res.Item
		key, ok := includeKey(job.RemoteRoot, it.Remote)
		if !ok || (!it.Include && !recorded(key)) || res.Status != Done {
			continue
		}
		changed = true
		if it.Op == Delete {
			delete(next.Files, key)
			continue
		}
		sum, ok := r.sums[it.Remote]
		if !ok {
			delete(next.Files, key)
			continue
		}
		next.Files[key] = meta.IncludeEntry{SHA256: hex.EncodeToString(sum[:]), Size: r.sizes[it.Remote]}
		dirs[path.Dir(it.Remote)] = true
	}
	for _, it := range job.Identical {
		key, ok := includeKey(job.RemoteRoot, it.Remote)
		st, found := job.Inspection.State(it.Remote)
		if !ok || !it.Include || !found || !st.Exists {
			continue
		}
		e := meta.IncludeEntry{SHA256: hex.EncodeToString(st.Sum[:]), Size: st.Size, ModTime: st.ModTime}
		if old, ok := next.Files[key]; ok && old.SHA256 == e.SHA256 && old.Size == e.Size && (old.ModTime.Equal(e.ModTime) || e.ModTime.IsZero()) {
			continue
		}
		next.Files[key] = e
		changed = true
	}
	if !changed {
		return nil, false
	}
	// Record the server's times, so a later edit on the server shows.
	for d := range dirs {
		listed, err := listNames(r.live, r.c, d)
		if err != nil {
			continue
		}
		for _, res := range r.results {
			it := res.Item
			if it.Op != Upload || path.Dir(it.Remote) != d {
				continue
			}
			key, ok := includeKey(job.RemoteRoot, it.Remote)
			e, rec := next.Files[key]
			if !ok || !rec {
				continue
			}
			if se, ok := listed[path.Base(it.Remote)]; ok && se.Size == e.Size {
				e.ModTime = se.ModTime
				next.Files[key] = e
			}
		}
	}
	next.WrittenAt = time.Now().UTC().Truncate(time.Second)
	return next, true
}

// touchesIncludes reports whether the run will rewrite the include manifest.
func (r *runner) touchesIncludes() bool {
	job := r.job
	for _, it := range job.Items() {
		key, ok := includeKey(job.RemoteRoot, it.Remote)
		if !ok {
			continue
		}
		if it.Include {
			return true
		}
		if job.Includes != nil {
			if _, rec := job.Includes.Files[key]; rec {
				return true
			}
		}
	}
	for _, it := range job.Identical {
		if it.Include {
			return true
		}
	}
	return false
}
