package deploy

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/rasalas/hoist/internal/meta"
	"github.com/rasalas/hoist/internal/remote"
)

// PrepareReleaseLeftovers finds what hoist clean removes on a release
// target: staging folders, temp current links and temp files in shared/ and
// .hoist/, plus extra paths the caller found (old docroot folders, OPcache
// scripts), and with prune the releases beyond keep, never the live one.
// Nothing is backed up: none of it is live.
func PrepareReleaseLeftovers(ctx context.Context, c remote.Client, spec Spec, prune bool, keep int, extra []remote.Entry) (*Prepared, error) {
	sc, err := shell(c)
	if err != nil {
		return nil, err
	}
	root := spec.RemoteRoot
	cur, err := readCurrent(ctx, sc, root)
	if err != nil {
		return nil, err
	}
	ids, err := listReleases(ctx, sc, root)
	if err != nil {
		return nil, err
	}
	found, err := meta.FindReleaseLeftovers(ctx, c, root)
	if err != nil {
		return nil, err
	}
	for _, dir := range []string{meta.DirPath(root), remote.Join(root, meta.SharedDir)} {
		more, err := meta.FindLeftovers(ctx, c, root, dir, func(string, bool) bool { return false })
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return nil, err
		}
		found = append(found, more...)
	}
	found = append(found, extra...)
	if prune {
		found = append(found, pruneCandidates(root, cur, ids, keep)...)
	}
	p := newPrepared(c, spec)
	p.strategy = Releases{}
	p.insp = &Inspection{byRemote: map[string]int{}, Release: &ReleaseState{Current: cur, Releases: ids}}
	p.leftovers = found
	for _, e := range found {
		p.insp.Leftovers = append(p.insp.Leftovers, e.Path)
	}
	return p, nil
}

// pruneCandidates are the oldest releases beyond keep, the live one excepted.
func pruneCandidates(root, cur string, ids []string, keep int) []remote.Entry {
	if keep < 1 {
		keep = 1
	}
	var out []remote.Entry
	if len(ids) <= keep {
		return nil
	}
	for _, id := range ids[:len(ids)-keep] {
		if id != cur {
			out = append(out, remote.Entry{Name: id, Path: meta.ReleasePath(root, id), IsDir: true})
		}
	}
	return out
}

// IsReleaseFolder reports whether p is a release or staging folder below root.
func IsReleaseFolder(root, p string) (id string, ok bool) {
	if path.Dir(path.Clean(p)) != path.Clean(remote.Join(root, meta.ReleasesDir)) {
		return "", false
	}
	name := path.Base(p)
	if meta.IsStaging(name) {
		return strings.TrimSuffix(name, meta.StagingSuffix), true
	}
	return name, meta.IsReleaseID(name)
}

// cleanReleases removes approved leftovers and old releases (hoist clean).
func cleanReleases(ctx context.Context, sc remote.ShellClient, job *Job, on func(Event)) Outcome {
	start := time.Now()
	live := context.WithoutCancel(ctx)
	root := job.RemoteRoot
	out := Outcome{State: Complete}
	store := meta.Store{C: sc, Root: root}
	// current may have moved since the inspection only if the lock was broken; never remove what it points at.
	cur, err := readCurrent(live, sc, root)
	if err != nil {
		return Outcome{State: Unchanged, Err: err}
	}
	for _, p := range job.Leftovers {
		if ctx.Err() != nil {
			break
		}
		on(Event{Stage: StageClean, Index: -1, Status: Running, Detail: p})
		var err error
		if id, ok := IsReleaseFolder(root, p); ok {
			switch {
			case id == cur && !meta.IsStaging(path.Base(p)):
				err = fmt.Errorf("release %s is live", id)
			default:
				var code int
				if code, err = sc.Exec(live, rmCommand(p), remote.ExecOptions{}); err == nil && code != 0 {
					err = fmt.Errorf("rm exited with %d", code)
				}
				// A staging folder's records belong to it only while no finished release has its id.
				if err == nil && !(meta.IsStaging(path.Base(p)) && slices.Contains(job.Inspection.Release.Releases, id)) {
					err = store.RemoveRelease(live, id)
				}
			}
		} else if e, serr := sc.Stat(live, p); serr == nil && e.IsDir && !e.IsLink {
			var code int
			if code, err = sc.Exec(live, rmCommand(p), remote.ExecOptions{}); err == nil && code != 0 {
				err = fmt.Errorf("rm exited with %d", code)
			}
		} else {
			err = sc.Remove(live, p)
		}
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			out.Warnings = append(out.Warnings, fmt.Sprintf("%s: %v", p, err))
			on(Event{Stage: StageClean, Index: -1, Status: Failed, Detail: p, Err: err})
			continue
		}
		out.Cleaned = append(out.Cleaned, p)
		on(Event{Stage: StageClean, Index: -1, Status: Done, Detail: p})
	}
	if ctx.Err() != nil && len(out.Cleaned) < len(job.Leftovers) {
		out.Err = ctx.Err()
	}
	out.Took = time.Since(start)
	return out
}
