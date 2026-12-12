package deploy

import (
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/rasalas/hoist/internal/gitdiff"
	"github.com/rasalas/hoist/internal/private"
	"github.com/rasalas/hoist/internal/remote"
	"github.com/rasalas/hoist/internal/task"
)

// ManifestSchema is the version of manifest.json hoist writes.
const ManifestSchema = 1

// Manifest kinds.
const (
	KindDeploy   = "deploy"
	KindRollback = "rollback"
	KindEdit     = "edit"    // hoist edit of one server file
	KindRestore  = "restore" // hoist restore from a snapshot
	KindMkdir    = "mkdir"   // a folder created from the remote picker
	KindMark     = "mark"    // hoist mark wrote the deploy marker
	KindClean    = "clean"   // hoist clean --ignored removed ignored copies
	KindDocroot  = "docroot" // hoist docroot replaced the web folder by a link
	// KindDocrootRemoval: hoist docroot --remove-old deleted the folder set aside.
	KindDocrootRemoval = "docroot-removal"
)

// Manifest states.
const (
	StatePending      = "pending"      // written before anything changed on the server
	StateDeployed     = "deployed"     // the run completed (marker may still have failed)
	StateUnchanged    = "unchanged"    // failed or aborted before anything went live
	StateRestored     = "restored"     // a late failure; originals were put back
	StateInconsistent = "inconsistent" // a late failure and restoring failed too
)

// Entry actions.
const (
	ActionOverwrite = "overwrite"
	ActionCreate    = "create"
	ActionDelete    = "delete"
)

// Manifest describes one backup: what the server had before a run, and what
// the run changed. It lives in .hoist/backups/<id>/manifest.json.
type Manifest struct {
	Schema int    `json:"schema"`
	ID     string `json:"id"`
	Kind   string `json:"kind"`
	// Strategy names the deploy strategy that made the run; empty means filephase.
	Strategy     string          `json:"strategy,omitempty"`
	Target       string          `json:"target"`
	RemoteRoot   string          `json:"remote_root"`
	CreatedAt    time.Time       `json:"created_at"`
	State        string          `json:"state"`
	Commit       string          `json:"commit,omitempty"` // HEAD of the deploy
	Base         string          `json:"base,omitempty"`   // base commit of the deploy
	RollsBack    string          `json:"rolls_back,omitempty"`
	Snapshot     string          `json:"snapshot,omitempty"` // restored snapshot
	RolledBackBy string          `json:"rolled_back_by,omitempty"`
	Entries      []ManifestEntry `json:"entries"`
	CreatedDirs  []string        `json:"created_dirs,omitempty"`
	// RemovedDirs are empty folders the run removed after its deletes, deepest first.
	RemovedDirs []string `json:"removed_dirs,omitempty"`
	// WroteMarker is set when the run wrote (or removed) deployed.json;
	// WrittenMarker is what it wrote.
	WroteMarker   bool            `json:"wrote_marker"`
	WrittenMarker json.RawMessage `json:"written_marker,omitempty"`
	// HadMarker and PreviousMarker hold deployed.json as it was before the run.
	HadMarker      bool            `json:"had_marker"`
	PreviousMarker json.RawMessage `json:"previous_marker,omitempty"`
	// Release targets (ADR 039): the release current pointed at after and
	// before the run, and the tasks it ran (output redacted).
	Release         string        `json:"release,omitempty"`
	PreviousRelease string        `json:"previous_release,omitempty"`
	Tasks           []task.Result `json:"tasks,omitempty"`
	// Docroot is what hoist docroot changed (ADR 041).
	Docroot *DocrootChange `json:"docroot,omitempty"`
}

// ManifestEntry is one file the run changed.
type ManifestEntry struct {
	Path      string `json:"path"` // relative to the remote root
	Action    string `json:"action"`
	Existed   bool   `json:"existed"`
	Size      int64  `json:"size,omitempty"`   // original
	SHA256    string `json:"sha256,omitempty"` // original
	File      string `json:"file,omitempty"`   // saved original, relative to the backup folder
	NewSize   int64  `json:"new_size,omitempty"`
	NewSHA256 string `json:"new_sha256,omitempty"` // what the run wrote
	// Include: an include file or one includes.json recorded, so a rollback records it again.
	Include bool `json:"include,omitempty"`
}

// Backups is the .hoist/backups folder of a project.
type Backups struct{ Dir string }

var slugRE = regexp.MustCompile(`[^a-zA-Z0-9_.-]+`)

// Create makes a new, empty backup folder and returns its id and path.
func (b Backups) Create(now time.Time, target string) (string, string, error) {
	// Backups can hold credentials (.env, config files): owner only, also for older folders.
	if err := private.Root(b.Dir); err != nil {
		return "", "", err
	}
	// Backups hold server files; never let them reach git, even without hoist init.
	gi := filepath.Join(b.Dir, ".gitignore")
	if _, err := os.Stat(gi); errors.Is(err, fs.ErrNotExist) {
		_ = private.WriteFile(gi, []byte("*\n"))
	}
	base := now.UTC().Format("20060102T150405Z") + "-" + slugRE.ReplaceAllString(target, "-")
	id := base
	for i := 2; ; i++ {
		dir := filepath.Join(b.Dir, id)
		err := private.Mkdir(dir)
		if err == nil {
			return id, dir, nil
		}
		if !errors.Is(err, fs.ErrExist) {
			return "", "", err
		}
		id = fmt.Sprintf("%s-%d", base, i)
	}
}

// Path returns the folder of a backup id.
func (b Backups) Path(id string) string { return filepath.Join(b.Dir, id) }

// Load reads a backup's manifest.
func (b Backups) Load(id string) (*Manifest, error) {
	if id == "" || strings.ContainsAny(id, `/\`) || strings.HasPrefix(id, ".") {
		return nil, fmt.Errorf("invalid backup id %q", id)
	}
	data, err := os.ReadFile(filepath.Join(b.Path(id), "manifest.json"))
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, fmt.Errorf("backup %s not found in %s", id, b.Dir)
		}
		return nil, err
	}
	var m Manifest
	if err := json.Unmarshal(data, &m); err != nil {
		return nil, fmt.Errorf("backup %s: invalid manifest: %w", id, err)
	}
	if m.Schema < 1 || m.ID != id {
		return nil, fmt.Errorf("backup %s: manifest does not match its folder", id)
	}
	return &m, nil
}

// List returns the manifests for target (all targets when empty), oldest first.
func (b Backups) List(target string) ([]*Manifest, error) {
	des, err := os.ReadDir(b.Dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []*Manifest
	for _, de := range des {
		if !de.IsDir() {
			continue
		}
		m, err := b.Load(de.Name())
		if err != nil {
			continue // a folder without a manifest is an aborted run
		}
		if target == "" || m.Target == target {
			out = append(out, m)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

// Latest returns the newest deploy or edit of target that completed and was not rolled back.
func (b Backups) Latest(target string) (*Manifest, error) {
	all, err := b.List(target)
	if err != nil {
		return nil, err
	}
	for i := len(all) - 1; i >= 0; i-- {
		m := all[i]
		if m.Kind != KindRollback && m.Kind != KindDocrootRemoval && m.State == StateDeployed && m.RolledBackBy == "" {
			return m, nil
		}
	}
	return nil, fmt.Errorf("no deploy of %q to roll back in %s", target, b.Dir)
}

// Save writes the manifest atomically.
func (b Backups) Save(m *Manifest) error { return SaveManifest(b.Path(m.ID), m) }

// SaveManifest writes manifest.json into dir atomically.
func SaveManifest(dir string, m *Manifest) error {
	m.Schema = ManifestSchema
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

func hexSum(sum [32]byte) string { return hex.EncodeToString(sum[:]) }

func parseSum(s string) ([32]byte, bool) {
	var sum [32]byte
	b, err := hex.DecodeString(s)
	if err != nil || len(b) != 32 {
		return sum, false
	}
	copy(sum[:], b)
	return sum, true
}

// RollbackPlan is what undoing a backup takes.
type RollbackPlan struct {
	Uploads      []Item // originals put back (Local points into the backup)
	Deletes      []Item // files the deploy created
	Expect       map[string]Expect
	Marker       []byte // previous deployed.json; nil with RemoveMarker set
	RemoveMarker bool
	RemoveDirs   []string // folders the deploy created, deepest first
	Mkdirs       []string // folders the deploy removed, parents first
	// Release is the release to switch back to (releases).
	Release string
}

// planRollback turns a manifest into the operations that restore the server
// to the state before a FilePhase run. dir is the backup folder.
func planRollback(m *Manifest, dir string) (RollbackPlan, error) {
	rp := RollbackPlan{Expect: map[string]Expect{}}
	join := func(rel string) string { return remote.Join(m.RemoteRoot, rel) }
	for _, e := range m.Entries {
		remotePath := join(e.Path)
		after := ExpectAbsent()
		if e.Action != ActionDelete {
			sum, ok := parseSum(e.NewSHA256)
			after = Expect{Known: ok, Exists: true, Size: e.NewSize, Sum: sum}
		}
		switch {
		case e.Existed:
			if e.File == "" {
				return rp, fmt.Errorf("backup %s: no saved copy of %s", m.ID, e.Path)
			}
			local := filepath.Join(dir, filepath.FromSlash(e.File))
			fi, err := os.Stat(local)
			if err != nil {
				return rp, fmt.Errorf("backup %s: %w", m.ID, err)
			}
			if size, sum, err := hashFile(local); err != nil || hexSum(sum) != e.SHA256 || size != e.Size {
				return rp, fmt.Errorf("backup %s: saved copy of %s is damaged", m.ID, e.Path)
			}
			kind := gitdiff.Modified
			if e.Action == ActionDelete {
				kind = gitdiff.Added
			}
			rp.Uploads = append(rp.Uploads, Item{Op: Upload, Kind: kind, Rel: e.Path, Local: local, Remote: remotePath, Size: fi.Size(), Include: e.Include})
		case e.Action == ActionCreate:
			rp.Deletes = append(rp.Deletes, Item{Op: Delete, Kind: gitdiff.Deleted, Rel: e.Path, Remote: remotePath})
		default:
			continue // deleting a file that was already gone changed nothing
		}
		rp.Expect[remotePath] = after
	}
	switch {
	case !m.WroteMarker: // the run left the marker alone, so does the rollback
	case m.HadMarker:
		rp.Marker = []byte(m.PreviousMarker)
	default:
		rp.RemoveMarker = true
	}
	for i := len(m.CreatedDirs) - 1; i >= 0; i-- {
		rp.RemoveDirs = append(rp.RemoveDirs, m.CreatedDirs[i])
	}
	for i := len(m.RemovedDirs) - 1; i >= 0; i-- {
		rp.Mkdirs = append(rp.Mkdirs, m.RemovedDirs[i])
	}
	sortItems(rp.Uploads)
	sortItems(rp.Deletes)
	return rp, nil
}

func sortItems(items []Item) {
	sort.SliceStable(items, func(i, j int) bool { return items[i].Rel < items[j].Rel })
}
