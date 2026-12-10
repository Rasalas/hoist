package deploy

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"time"

	"github.com/rasalas/hoist/internal/meta"
	"github.com/rasalas/hoist/internal/remote"
)

// DocrootChange replaces a fixed web folder by a link to the live release,
// or puts the folder back (ADR 041).
type DocrootChange struct {
	Path  string `json:"path"`            // the docroot as the server resolves it
	Link  string `json:"link"`            // what the link points at
	Aside string `json:"aside,omitempty"` // where the old folder is kept; "" when there was none
	// Revert removes the link and moves Aside back (hoist rollback).
	Revert bool `json:"-"`
}

// Docroot kinds.
const (
	DocrootDir     = "dir"
	DocrootLink    = "link"
	DocrootFile    = "file"
	DocrootMissing = "missing"
)

// DocrootState is what a docroot is on the server.
type DocrootState struct {
	Kind   string
	Target string // of a link
}

func (s DocrootState) String() string {
	if s.Kind == DocrootLink {
		return s.Kind + ":" + s.Target
	}
	return s.Kind
}

// ReadDocroot looks at p without following a link there.
func ReadDocroot(ctx context.Context, c remote.Client, p string) (DocrootState, error) {
	sc, err := shell(c)
	if err != nil {
		return DocrootState{}, err
	}
	if t, err := sc.ReadLink(ctx, p); err == nil {
		return DocrootState{Kind: DocrootLink, Target: t}, nil
	}
	e, err := c.Stat(ctx, p)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return DocrootState{Kind: DocrootMissing}, nil
	case err != nil:
		return DocrootState{}, err
	case e.IsDir:
		return DocrootState{Kind: DocrootDir}, nil
	}
	return DocrootState{Kind: DocrootFile}, nil
}

// DocrootError is a docroot hoist will not change as asked.
type DocrootError struct{ Msg string }

func (e *DocrootError) Error() string { return e.Msg }

// PrepareDocroot prepares a docroot change: it reads the docroot and the
// live release and creates the backup folder the manifest goes to.
func PrepareDocroot(ctx context.Context, c remote.Client, spec Spec) (*Prepared, error) {
	d := spec.Docroot
	if d == nil {
		return nil, errors.New("deploy: PrepareDocroot needs a docroot change")
	}
	st, err := ReadDocroot(ctx, c, d.Path)
	if err != nil {
		return nil, err
	}
	switch {
	case !d.Revert && st.Kind == DocrootFile:
		return nil, &DocrootError{Msg: d.Path + " is a file, not a folder"}
	case !d.Revert && st.Kind == DocrootLink:
		return nil, &DocrootError{Msg: fmt.Sprintf("%s is already a link (to %s)", d.Path, st.Target)}
	case d.Revert && (st.Kind != DocrootLink || st.Target != d.Link):
		return nil, &DocrootError{Msg: fmt.Sprintf("%s is no longer the link to %s that hoist made (%s now)", d.Path, d.Link, st)}
	}
	if d.Revert && d.Aside != "" {
		if e, err := c.Stat(ctx, d.Aside); err != nil || !e.IsDir {
			return nil, &DocrootError{Msg: "the old folder " + d.Aside + " is gone; hoist clean may have removed it"}
		}
	}
	if !d.Revert && st.Kind == DocrootMissing {
		d.Aside = ""
	}
	p := newPrepared(c, spec)
	p.insp = &Inspection{byRemote: map[string]int{}, Docroot: st.String()}
	if IsWholeRelease(spec.Strategy) {
		sc, err := shell(c)
		if err != nil {
			return nil, err
		}
		cur, err := readCurrent(ctx, sc, spec.RemoteRoot)
		if err != nil {
			return nil, err
		}
		p.insp.Release = &ReleaseState{Current: cur}
	}
	if err := p.createBackup(); err != nil {
		return nil, err
	}
	return p, nil
}

// DocrootState is the docroot the inspection found.
func (p *Prepared) DocrootState() string {
	if p == nil || p.insp == nil {
		return ""
	}
	return p.insp.Docroot
}

// runDocroot makes the approved docroot change: a link under a temp name,
// the folder renamed aside, the link renamed into place. Between the two
// renames the docroot is briefly missing; a folder cannot be swapped for a
// link atomically.
func (p *Prepared) runDocroot(ctx context.Context) Outcome {
	start := time.Now()
	s, d := p.spec, *p.spec.Docroot
	out := Outcome{State: Unchanged}
	sc, err := shell(p.c)
	if err != nil {
		out.Err = err
		return out
	}
	// Once started, the renames finish together even after ctrl+c.
	ctx = context.WithoutCancel(ctx)
	tmp := meta.TempName(d.Path, meta.NewRunID())
	if d.Revert {
		out = revertDocroot(ctx, sc, d, tmp)
	} else {
		out = convertDocroot(ctx, sc, d, tmp)
	}
	out.Took = time.Since(start)
	if out.State == Unchanged {
		p.Discard()
		return out
	}
	m := &Manifest{ID: p.backupID, Kind: KindDocroot, Target: s.Target, RemoteRoot: s.RemoteRoot, CreatedAt: time.Now().UTC().Truncate(time.Second),
		State: StateDeployed, RollsBack: s.RollsBack, Docroot: &d, Entries: []ManifestEntry{}}
	if d.Revert {
		m.Kind = KindRollback
	}
	if out.State == Inconsistent {
		m.State = StateInconsistent
	}
	if rs := p.insp.Release; rs != nil {
		m.Release = rs.Current
	}
	p.mu.Lock()
	p.kept = true
	p.mu.Unlock()
	if err := SaveManifest(p.backupDir, m); err != nil {
		out.Warnings = append(out.Warnings, "could not write the backup manifest: "+err.Error())
	}
	return out
}

func convertDocroot(ctx context.Context, sc remote.ShellClient, d DocrootChange, tmp string) Outcome {
	out := Outcome{State: Unchanged}
	if err := sc.Symlink(ctx, d.Link, tmp); err != nil {
		out.Err = fmt.Errorf("create the link %s: %w", tmp, err)
		return out
	}
	drop := func() { _ = sc.Remove(ctx, tmp) }
	if d.Aside != "" {
		if err := sc.PosixRename(ctx, d.Path, d.Aside); err != nil {
			drop()
			out.Err = fmt.Errorf("move %s aside: %w", d.Path, err)
			return out
		}
	}
	if err := sc.PosixRename(ctx, tmp, d.Path); err != nil {
		out.Err = fmt.Errorf("put the link at %s: %w", d.Path, err)
		if d.Aside != "" {
			if rerr := sc.PosixRename(ctx, d.Aside, d.Path); rerr != nil {
				out.State = Inconsistent
				out.RestoreErrs = append(out.RestoreErrs, fmt.Errorf("move %s back to %s: %w", d.Aside, d.Path, rerr))
				return out
			}
		}
		drop()
		return out
	}
	out.State = Complete
	return out
}

func revertDocroot(ctx context.Context, sc remote.ShellClient, d DocrootChange, tmp string) Outcome {
	out := Outcome{State: Unchanged}
	if err := sc.PosixRename(ctx, d.Path, tmp); err != nil {
		out.Err = fmt.Errorf("move the link %s away: %w", d.Path, err)
		return out
	}
	if d.Aside != "" {
		if err := sc.PosixRename(ctx, d.Aside, d.Path); err != nil {
			out.Err = fmt.Errorf("move %s back to %s: %w", d.Aside, d.Path, err)
			if rerr := sc.PosixRename(ctx, tmp, d.Path); rerr != nil {
				out.State = Inconsistent
				out.RestoreErrs = append(out.RestoreErrs, fmt.Errorf("put the link back at %s: %w", d.Path, rerr))
			}
			return out
		}
	}
	out.State = Complete
	if err := sc.Remove(ctx, tmp); err != nil {
		out.Warnings = append(out.Warnings, fmt.Sprintf("could not remove the old link %s: %v", tmp, err))
	}
	return out
}
