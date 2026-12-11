package meta

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"path"
	"sort"
	"strings"

	"github.com/rasalas/hoist/internal/remote"
)

// maxMarkerSize caps how much of deployed.json is read.
const maxMarkerSize = 1 << 20

// Store reads and writes .hoist/ below one remote root.
type Store struct {
	C    remote.Client
	Root string
}

// State is what .hoist/ on the server holds.
type State struct {
	Exists bool    // the folder exists
	Marker *Marker // nil without a marker or when it is damaged
	// MarkerRaw is deployed.json as stored, also when it does not parse,
	// so a rollback can put it back unchanged.
	MarkerRaw []byte
	// MarkerErr explains a marker that exists but does not parse.
	MarkerErr error
	Htaccess  bool     // .htaccess is listed (servers that hide dotfiles never list it)
	Leftovers []string // temp files of interrupted marker writes
	// Includes is the include manifest, nil without one or when it is damaged
	// (IncludesErr); IncludesRaw is includes.json as stored.
	Includes    *Includes
	IncludesRaw []byte
	IncludesErr error
	// Lock is the deploy lock, nil without one (ADR 030).
	Lock *Lock
}

// ReadState lists .hoist/ once and reads the marker when there is one.
func (s Store) ReadState(ctx context.Context) (State, error) {
	var st State
	dir := DirPath(s.Root)
	entries, err := s.C.List(ctx, dir)
	if errors.Is(err, fs.ErrNotExist) {
		return st, nil
	}
	if err != nil {
		return st, fmt.Errorf("list %s: %w", dir, err)
	}
	st.Exists = true
	hasMarker, hasIncludes, hasLock := false, false, false
	for _, e := range entries {
		switch {
		case e.IsDir:
		case e.Name == MarkerFile:
			hasMarker = true
		case e.Name == IncludesFile:
			hasIncludes = true
		case e.Name == LockFile:
			hasLock = true
		case e.Name == HtaccessFile:
			st.Htaccess = true
		case IsLeftover(e.Name):
			st.Leftovers = append(st.Leftovers, e.Path)
		}
	}
	if hasLock {
		st.Lock, _ = s.ReadLock(ctx) // a damaged or vanished lock does not hold anything
	}
	if hasIncludes {
		st.Includes, st.IncludesRaw, st.IncludesErr = s.readIncludes(ctx)
		switch {
		case errors.Is(st.IncludesErr, fs.ErrNotExist):
			st.IncludesErr = nil
		case st.IncludesRaw == nil && st.IncludesErr != nil:
			return st, st.IncludesErr
		}
	}
	if !hasMarker {
		return st, nil
	}
	p := MarkerPath(s.Root)
	var buf bytes.Buffer
	if err := s.C.Download(ctx, p, &buf, maxMarkerSize); err != nil {
		return st, fmt.Errorf("read %s: %w", p, err)
	}
	st.MarkerRaw = buf.Bytes()
	if st.Marker, err = ParseMarker(st.MarkerRaw); err != nil {
		st.MarkerErr = fmt.Errorf("%s: %w", p, err)
	}
	return st, nil
}

// ReadMarker fetches the marker. A missing marker returns nil without error;
// a damaged one returns its raw bytes with the error.
func (s Store) ReadMarker(ctx context.Context) (*Marker, []byte, error) {
	st, err := s.ReadState(ctx)
	if err != nil {
		return nil, nil, err
	}
	return st.Marker, st.MarkerRaw, st.MarkerErr
}

// ReadIncludes fetches the include manifest without listing .hoist/. A
// missing one returns nil; a damaged one its raw bytes with the error.
func (s Store) ReadIncludes(ctx context.Context) (*Includes, []byte, error) {
	m, raw, err := s.readIncludes(ctx)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil, nil
	}
	return m, raw, err
}

// readFile downloads a file that may be missing. FTP servers answer a
// missing file's RETR with a bare 550, so Stat decides, before and after.
func (s Store) readFile(ctx context.Context, p string, limit int64) ([]byte, error) {
	if _, err := s.C.Stat(ctx, p); err != nil {
		return nil, err
	}
	var buf bytes.Buffer
	if err := s.C.Download(ctx, p, &buf, limit); err != nil {
		if _, serr := s.C.Stat(ctx, p); errors.Is(serr, fs.ErrNotExist) {
			return nil, serr // removed in between
		}
		return nil, err
	}
	return buf.Bytes(), nil
}

func (s Store) readIncludes(ctx context.Context) (*Includes, []byte, error) {
	p := IncludesPath(s.Root)
	raw, err := s.readFile(ctx, p, maxIncludesSize)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil, err
		}
		return nil, nil, fmt.Errorf("read %s: %w", p, err)
	}
	m, err := ParseIncludes(raw)
	if err != nil {
		return nil, raw, fmt.Errorf("%s: %w", p, err)
	}
	return m, raw, nil
}

// WriteIncludes writes .htaccess and the include manifest, through temp
// names when runID is set.
func (s Store) WriteIncludes(ctx context.Context, raw []byte, runID string) error {
	if err := s.C.MkdirAll(ctx, DirPath(s.Root)); err != nil {
		return fmt.Errorf("create %s folder: %w", Dir, err)
	}
	if err := Put(ctx, s.C, strings.NewReader(Htaccess), HtaccessPath(s.Root), runID); err != nil {
		return fmt.Errorf("write %s/%s: %w", Dir, HtaccessFile, err)
	}
	if err := Put(ctx, s.C, bytes.NewReader(raw), IncludesPath(s.Root), runID); err != nil {
		return fmt.Errorf("write %s/%s: %w", Dir, IncludesFile, err)
	}
	return nil
}

// RemoveIncludes deletes the include manifest; a missing one is fine.
func (s Store) RemoveIncludes(ctx context.Context) error {
	if err := s.C.Remove(ctx, IncludesPath(s.Root)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("remove %s/%s: %w", Dir, IncludesFile, err)
	}
	return nil
}

// WriteMarker writes .htaccess and the marker. With runID set both go to
// temp names first and are renamed into place.
func (s Store) WriteMarker(ctx context.Context, raw []byte, runID string) error {
	if err := s.C.MkdirAll(ctx, DirPath(s.Root)); err != nil {
		return fmt.Errorf("create %s folder: %w", Dir, err)
	}
	if err := Put(ctx, s.C, strings.NewReader(Htaccess), HtaccessPath(s.Root), runID); err != nil {
		return fmt.Errorf("write %s/%s: %w", Dir, HtaccessFile, err)
	}
	if err := Put(ctx, s.C, bytes.NewReader(raw), MarkerPath(s.Root), runID); err != nil {
		return fmt.Errorf("write %s/%s: %w", Dir, MarkerFile, err)
	}
	return nil
}

// RemoveMarker deletes the marker; a missing one is fine.
func (s Store) RemoveMarker(ctx context.Context) error {
	if err := s.C.Remove(ctx, MarkerPath(s.Root)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("remove %s/%s: %w", Dir, MarkerFile, err)
	}
	return nil
}

// CleanLeftovers removes temp files of interrupted runs. Only leftover
// names are touched; anything else is reported and kept.
func (s Store) CleanLeftovers(ctx context.Context, paths []string) (cleaned []string, problems []error) {
	for _, p := range paths {
		if !IsLeftover(path.Base(p)) {
			problems = append(problems, fmt.Errorf("%s is not a hoist temp file; left in place", p))
			continue
		}
		if err := s.C.Remove(ctx, p); err != nil && !errors.Is(err, fs.ErrNotExist) {
			problems = append(problems, fmt.Errorf("could not remove %s: %v", p, err))
			continue
		}
		cleaned = append(cleaned, p)
	}
	return cleaned, problems
}

// Put uploads r to dest. With runID set it uploads to a temp name next to
// dest and renames it into place, so dest is never half-written.
func Put(ctx context.Context, c remote.Client, r io.Reader, dest, runID string) error {
	if runID == "" {
		return c.Upload(ctx, r, dest)
	}
	tmp := TempName(dest, runID)
	if err := c.Upload(ctx, r, tmp); err != nil {
		_ = c.Remove(ctx, tmp)
		return err
	}
	return Replace(ctx, c, tmp, dest, runID)
}

// Replace renames tmp to final. A server that refuses to rename over an
// existing file gets the old file moved aside first, restored if the swap fails.
func Replace(ctx context.Context, c remote.Client, tmp, final, runID string) error {
	err := c.Rename(ctx, tmp, final)
	if err == nil {
		return nil
	}
	aside := AsideName(final, runID)
	if c.Rename(ctx, final, aside) != nil {
		_ = c.Remove(ctx, tmp)
		return fmt.Errorf("rename %s into place: %w", path.Base(tmp), err)
	}
	if err := c.Rename(ctx, tmp, final); err != nil {
		_ = c.Rename(ctx, aside, final)
		_ = c.Remove(ctx, tmp)
		return fmt.Errorf("rename %s into place: %w", path.Base(tmp), err)
	}
	_ = c.Remove(ctx, aside)
	return nil
}

// FindLeftovers walks dir and returns temp and set-aside files of
// interrupted runs. skip gets paths relative to root; .hoist/ is always searched.
func FindLeftovers(ctx context.Context, c remote.Client, root, dir string, skip func(rel string, isDir bool) bool) ([]remote.Entry, error) {
	var out []remote.Entry
	err := remote.Walk(ctx, c, dir, func(e remote.Entry) error {
		rel := strings.TrimPrefix(strings.TrimPrefix(e.Path, strings.TrimSuffix(root, "/")), "/")
		if e.IsDir {
			if rel != Dir && skip(rel, true) {
				return remote.ErrSkipDir
			}
			return nil
		}
		if IsLeftover(e.Name) {
			out = append(out, e)
		}
		return nil
	})
	sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	return out, err
}

// maxAgentStatus caps how much of the agent's status file is read.
const maxAgentStatus = 1 << 20

// ReadAgentStatus reads the status file of PHP agent id (ADR 052); an
// error matching fs.ErrNotExist when there is none yet.
func (s Store) ReadAgentStatus(ctx context.Context, id string) ([]byte, error) {
	return s.readFile(ctx, AgentFile(s.Root, id, AgentStatus), maxAgentStatus)
}
