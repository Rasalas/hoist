// Package snapshot copies a target's remote files into a local folder
// (hoist backup) and reads such copies back for hoist restore.
package snapshot

import (
	"archive/tar"
	"compress/gzip"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/rasalas/hoist/internal/private"
)

// Schema versions manifest.json.
const Schema = 1

// File is one server file in a snapshot.
type File struct {
	Path    string    `json:"path"` // relative to the remote root, slash-separated
	Size    int64     `json:"size"`
	ModTime time.Time `json:"mtime,omitzero"`
	Mode    string    `json:"mode,omitempty"` // octal permissions, when the server reports them
	SHA256  string    `json:"sha256"`
	Linked  bool      `json:"linked,omitempty"` // hard-linked or copied from the base snapshot
	// Stored is where the copy lives when it is not files/<path>: case/<sha256>
	// for a path that collides with another on a case-insensitive disk (ADR 025).
	Stored string `json:"stored,omitempty"`
}

// Local is where the snapshot folder dir keeps the copy of f.
func (f File) Local(dir string) string {
	if f.Stored != "" {
		return filepath.Join(dir, filepath.FromSlash(f.Stored))
	}
	return FilePath(dir, f.Path)
}

// Manifest describes a snapshot.
type Manifest struct {
	Schema       int             `json:"schema"`
	ID           string          `json:"id"`
	Target       string          `json:"target"`
	RemoteRoot   string          `json:"remote_root"`
	CreatedAt    time.Time       `json:"created_at"`
	FinishedAt   time.Time       `json:"finished_at,omitzero"`
	HoistVersion string          `json:"hoist_version"`
	Complete     bool            `json:"complete"`
	Paths        []string        `json:"paths,omitempty"` // limited to these, relative to the remote root
	Excludes     []string        `json:"excludes,omitempty"`
	Marker       json.RawMessage `json:"marker"`         // deploy marker at snapshot time; null when there was none
	Base         string          `json:"base,omitempty"` // snapshot whose unchanged files were reused
	Files        []File          `json:"files"`
	Errors       []string        `json:"errors,omitempty"`
	Skipped      []string        `json:"skipped,omitempty"` // symlinks, not followed
	// Release is the live release of a release target at snapshot time.
	Release string `json:"release,omitempty"`

	// Archive is set for snapshots stored as <id>.tar.gz (not saved).
	Archive bool `json:"-"`
}

// Bytes is the total size of the files.
func (m *Manifest) Bytes() int64 {
	var n int64
	for _, f := range m.Files {
		n += f.Size
	}
	return n
}

// Full reports whether the snapshot covers the whole remote root.
func (m *Manifest) Full() bool { return len(m.Paths) == 0 }

// File returns the entry for rel.
func (m *Manifest) File(rel string) (File, bool) {
	i := sort.Search(len(m.Files), func(i int) bool { return m.Files[i].Path >= rel })
	if i < len(m.Files) && m.Files[i].Path == rel {
		return m.Files[i], true
	}
	return File{}, false
}

// Store is a folder of snapshots, .hoist/snapshots by default.
type Store struct{ Dir string }

const archiveExt = ".tar.gz"

// Path is the folder of a snapshot.
func (s Store) Path(id string) string { return filepath.Join(s.Dir, id) }

// ArchivePath is where an archived snapshot lives.
func (s Store) ArchivePath(id string) string { return filepath.Join(s.Dir, id+archiveExt) }

// Create makes the folder for a new snapshot, readable by the owner only.
func (s Store) Create(now time.Time, target string) (id, dir string, err error) {
	if err := private.Root(s.Dir); err != nil {
		return "", "", err
	}
	gi := filepath.Join(s.Dir, ".gitignore")
	if _, err := os.Stat(gi); errors.Is(err, os.ErrNotExist) {
		_ = private.WriteFile(gi, []byte("# hoist snapshots contain server files; never commit them\n*\n"))
	}
	base := now.UTC().Format("20060102T150405Z") + "-" + target
	id = base
	for i := 2; ; i++ {
		_, e1 := os.Stat(s.Path(id))
		_, e2 := os.Stat(s.ArchivePath(id))
		if errors.Is(e1, os.ErrNotExist) && errors.Is(e2, os.ErrNotExist) {
			break
		}
		id = fmt.Sprintf("%s-%d", base, i)
	}
	dir = s.Path(id)
	if err := private.Mkdir(dir); err != nil {
		return "", "", err
	}
	return id, dir, nil
}

// Save writes manifest.json into dir atomically.
func Save(dir string, m *Manifest) error {
	m.Schema = Schema
	data, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	tmp := filepath.Join(dir, ".manifest.json.tmp")
	if err := private.WriteFile(tmp, append(data, '\n')); err != nil {
		return err
	}
	return os.Rename(tmp, filepath.Join(dir, "manifest.json"))
}

func parse(data []byte, id string) (*Manifest, error) {
	var m Manifest
	if err := json.Unmarshal(data, &m); err != nil {
		return nil, fmt.Errorf("snapshot %s: %w", id, err)
	}
	if m.Schema > Schema {
		return nil, fmt.Errorf("snapshot %s was written by a newer hoist (schema %d)", id, m.Schema)
	}
	sort.Slice(m.Files, func(i, j int) bool { return m.Files[i].Path < m.Files[j].Path })
	return &m, nil
}

// Load reads a snapshot's manifest, from its folder or its archive.
func (s Store) Load(id string) (*Manifest, error) {
	if strings.ContainsAny(id, `/\`) || id == "" || id == "." || id == ".." {
		return nil, fmt.Errorf("invalid snapshot id %q", id)
	}
	data, err := os.ReadFile(filepath.Join(s.Path(id), "manifest.json"))
	if err == nil {
		return parse(data, id)
	}
	if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	data, err = readArchiveManifest(s.ArchivePath(id))
	if errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("no snapshot %q in %s", id, s.Dir)
	}
	if err != nil {
		return nil, fmt.Errorf("snapshot %s: %w", id, err)
	}
	m, err := parse(data, id)
	if m != nil {
		m.Archive = true
	}
	return m, err
}

// List returns the snapshots of target (all when empty), oldest first.
func (s Store) List(target string) ([]*Manifest, error) {
	des, err := os.ReadDir(s.Dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []*Manifest
	for _, de := range des {
		id := de.Name()
		if !de.IsDir() {
			if !strings.HasSuffix(id, archiveExt) {
				continue
			}
			id = strings.TrimSuffix(id, archiveExt)
		}
		m, err := s.Load(id)
		if err != nil {
			continue // a folder without a manifest is a snapshot that never started
		}
		if target == "" || m.Target == target {
			out = append(out, m)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

// Latest returns the newest snapshot of target and root; complete limits it
// to snapshots that finished without errors and cover the whole root.
func (s Store) Latest(target, root string, complete bool) (*Manifest, error) {
	all, err := s.List(target)
	if err != nil {
		return nil, err
	}
	for i := len(all) - 1; i >= 0; i-- {
		m := all[i]
		if m.RemoteRoot == root && (!complete || (m.Complete && m.Full())) {
			return m, nil
		}
	}
	return nil, nil
}

// Remove deletes a snapshot folder or archive.
func (s Store) Remove(m *Manifest) error {
	if m.Archive {
		return os.Remove(s.ArchivePath(m.ID))
	}
	return os.RemoveAll(s.Path(m.ID))
}

// Archive packs the snapshot folder into <id>.tar.gz and removes the folder.
func (s Store) Archive(id string) (string, error) {
	dir, dst := s.Path(id), s.ArchivePath(id)
	tmp := dst + ".part"
	f, err := private.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_TRUNC)
	if err != nil {
		return "", err
	}
	err = writeArchive(f, dir)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(tmp, dst)
	}
	if err != nil {
		_ = os.Remove(tmp)
		return "", err
	}
	return dst, os.RemoveAll(dir)
}

func writeArchive(w io.Writer, dir string) error {
	gz := gzip.NewWriter(w)
	tw := tar.NewWriter(gz)
	add := func(p, name string) error {
		fi, err := os.Lstat(p)
		if err != nil {
			return err
		}
		h, err := tar.FileInfoHeader(fi, "")
		if err != nil {
			return err
		}
		h.Name, h.Uname, h.Gname, h.Uid, h.Gid = name, "", "", 0, 0
		if fi.IsDir() {
			h.Name += "/"
		}
		if err := tw.WriteHeader(h); err != nil {
			return err
		}
		if !fi.Mode().IsRegular() {
			return nil
		}
		f, err := os.Open(p)
		if err != nil {
			return err
		}
		defer f.Close()
		_, err = io.Copy(tw, f)
		return err
	}
	// The manifest goes first so listings read only the head of the archive.
	if err := add(filepath.Join(dir, "manifest.json"), "manifest.json"); err != nil {
		return err
	}
	for _, sub := range []string{"files", "case"} {
		files := filepath.Join(dir, sub)
		if _, err := os.Stat(files); err != nil {
			continue
		}
		err := filepath.WalkDir(files, func(p string, d os.DirEntry, err error) error {
			if err != nil {
				return err
			}
			rel, _ := filepath.Rel(dir, p)
			return add(p, filepath.ToSlash(rel))
		})
		if err != nil {
			return err
		}
	}
	if err := tw.Close(); err != nil {
		return err
	}
	return gz.Close()
}

func readArchiveManifest(p string) ([]byte, error) {
	f, err := os.Open(p)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		return nil, err
	}
	tr := tar.NewReader(gz)
	for {
		h, err := tr.Next()
		if err == io.EOF {
			return nil, errors.New("archive has no manifest.json")
		}
		if err != nil {
			return nil, err
		}
		if h.Name == "manifest.json" {
			return io.ReadAll(io.LimitReader(tr, 256<<20))
		}
	}
}

// Extract unpacks an archived snapshot into a new private folder below the
// store and returns it; the caller removes it.
func (s Store) Extract(id string) (string, error) {
	f, err := os.Open(s.ArchivePath(id))
	if err != nil {
		return "", err
	}
	defer f.Close()
	dir, err := private.MkdirTemp(s.Dir, ".extract-"+id+"-")
	if err != nil {
		return "", err
	}
	fail := func(err error) (string, error) {
		_ = os.RemoveAll(dir)
		return "", fmt.Errorf("extract %s: %w", id, err)
	}
	gz, err := gzip.NewReader(f)
	if err != nil {
		return fail(err)
	}
	tr := tar.NewReader(gz)
	for {
		h, err := tr.Next()
		if err == io.EOF {
			return dir, nil
		}
		if err != nil {
			return fail(err)
		}
		name := filepath.FromSlash(strings.TrimSuffix(h.Name, "/"))
		if !filepath.IsLocal(name) {
			return fail(fmt.Errorf("unsafe path %q", h.Name))
		}
		p := filepath.Join(dir, name)
		switch h.Typeflag {
		case tar.TypeDir:
			if err := private.MkdirAll(p); err != nil {
				return fail(err)
			}
		case tar.TypeReg:
			if err := private.MkdirAll(filepath.Dir(p)); err != nil {
				return fail(err)
			}
			out, err := private.OpenFile(p, os.O_WRONLY|os.O_CREATE|os.O_EXCL)
			if err != nil {
				return fail(err)
			}
			_, err = io.Copy(out, tr)
			if cerr := out.Close(); err == nil {
				err = cerr
			}
			if err != nil {
				return fail(err)
			}
		}
	}
}

// FilePath is where a snapshot folder keeps the copy of rel unless the
// manifest names another place (File.Local).
func FilePath(dir, rel string) string {
	return filepath.Join(dir, "files", filepath.FromSlash(rel))
}
