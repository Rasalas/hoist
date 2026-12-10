package meta

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/rasalas/hoist/internal/remote"
)

// Release-folder layout below the remote root of a release target (ADR 035).
const (
	ReleasesDir = "releases" // releases/<id>/, also .hoist/releases/<id>.json
	CurrentLink = "current"  // symlink to releases/<id>
	SharedDir   = "shared"
)

// Release states in a ReleaseRecord.
const (
	ReleaseStaging = "staging" // uploading; not linked as current yet
	ReleaseActive  = "active"  // current points at it
	ReleaseRetired = "retired" // was active, kept for rollback
)

// ReleaseSchema is the version of .hoist/releases/<id>.json hoist writes.
const ReleaseSchema = 1

// maxReleaseRecordSize and maxSumsSize cap what is read of a record and a checksum file.
const (
	maxReleaseRecordSize = 1 << 20
	maxSumsSize          = 256 << 20
)

// ReleaseRecord is .hoist/releases/<id>.json: what a release holds and how
// it came to be.
type ReleaseRecord struct {
	Schema int    `json:"schema"`
	ID     string `json:"id"`
	State  string `json:"state"`
	Commit string `json:"commit"`
	Branch string `json:"branch,omitempty"`
	// Uncommitted is set when working-tree changes were overlaid on Commit;
	// Overlay lists those paths (owner decision 4).
	Uncommitted bool     `json:"uncommitted,omitempty"`
	Overlay     []string `json:"overlay,omitempty"`
	// Base is the release a partial push copied before applying its changes.
	Base string `json:"base,omitempty"`
	// Previous is the release that was active before this one.
	Previous     string    `json:"previous,omitempty"`
	CreatedAt    time.Time `json:"created_at"`
	ActivatedAt  time.Time `json:"activated_at,omitzero"`
	User         string    `json:"user,omitempty"`
	HoistVersion string    `json:"hoist_version"`
	Target       string    `json:"target"`
	// Backup is the backup id on the machine that deployed.
	Backup string `json:"backup,omitempty"`
}

var releaseIDRE = regexp.MustCompile(`^[0-9]{8}T[0-9]{6}Z-[0-9a-f]{7,64}(-wip)?$`)

// NewReleaseID names a release after its UTC creation time and short
// commit, with -wip when uncommitted changes are overlaid.
func NewReleaseID(at time.Time, commit string, uncommitted bool) string {
	short := commit
	if len(short) > 7 {
		short = short[:7]
	}
	id := at.UTC().Format("20060102T150405Z") + "-" + short
	if uncommitted {
		id += "-wip"
	}
	return id
}

// IsReleaseID reports whether s is a release id hoist made.
func IsReleaseID(s string) bool { return releaseIDRE.MatchString(s) }

// ReleaseTime is when the release with id was created.
func ReleaseTime(id string) (time.Time, bool) {
	if !IsReleaseID(id) {
		return time.Time{}, false
	}
	t, err := time.Parse("20060102T150405Z", id[:16])
	return t, err == nil
}

// ReleasePath is the folder of release id below the remote root.
func ReleasePath(root, id string) string { return remote.Join(root, ReleasesDir+"/"+id) }

// StagingSuffix marks a release folder that is still being uploaded.
const StagingSuffix = ".hoist-staging"

// StagingPath is where release id is uploaded before it is renamed into place.
func StagingPath(root, id string) string { return ReleasePath(root, id) + StagingSuffix }

// CurrentPath is the current symlink below the remote root.
func CurrentPath(root string) string { return remote.Join(root, CurrentLink) }

// CurrentTempPath is the link a switch creates before renaming it over current.
func CurrentTempPath(root, runID string) string { return TempName(CurrentPath(root), runID) }

// ReleaseRecordPath and ReleaseSumsPath are the files describing release id in .hoist/releases/.
func ReleaseRecordPath(root, id string) string {
	return DirPath(root) + "/" + ReleasesDir + "/" + id + ".json"
}

func ReleaseSumsPath(root, id string) string {
	return DirPath(root) + "/" + ReleasesDir + "/" + id + ".sha256"
}

// IsStaging reports whether name is a release folder an interrupted run
// left half-uploaded.
func IsStaging(name string) bool {
	return strings.HasSuffix(name, StagingSuffix) && IsReleaseID(strings.TrimSuffix(name, StagingSuffix))
}

// Encode renders the record as indented JSON.
func (r *ReleaseRecord) Encode() []byte {
	b, _ := json.MarshalIndent(r, "", "  ")
	return append(b, '\n')
}

// ParseReleaseRecord decodes and checks a release record.
func ParseReleaseRecord(data []byte) (*ReleaseRecord, error) {
	var r ReleaseRecord
	if err := json.Unmarshal(data, &r); err != nil {
		return nil, fmt.Errorf("invalid release record: %w", err)
	}
	switch {
	case r.Schema < 1:
		return nil, errors.New("invalid release record: missing schema")
	case !IsReleaseID(r.ID):
		return nil, fmt.Errorf("invalid release record: bad id %q", r.ID)
	case !commitRE.MatchString(r.Commit):
		return nil, fmt.Errorf("invalid release record: commit %q is not a full hash", r.Commit)
	}
	switch r.State {
	case ReleaseStaging, ReleaseActive, ReleaseRetired:
	default:
		return nil, fmt.Errorf("invalid release record: unknown state %q", r.State)
	}
	return &r, nil
}

// FormatSums renders sha256 hashes per release-relative path in the format
// `sha256sum -c` reads, sorted by path.
func FormatSums(sums map[string]string) []byte {
	paths := make([]string, 0, len(sums))
	for p := range sums {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	var b bytes.Buffer
	for _, p := range paths {
		if strings.ContainsAny(p, "\\\n") {
			// GNU coreutils escapes such names and marks the line with a leading backslash.
			b.WriteString(`\` + sums[p] + "  " + strings.NewReplacer(`\`, `\\`, "\n", `\n`).Replace(p) + "\n")
			continue
		}
		b.WriteString(sums[p] + "  " + p + "\n")
	}
	return b.Bytes()
}

var sumLineRE = regexp.MustCompile(`^(\\?)([0-9a-f]{64}) [ *](.+)$`)

// ParseSums reads what FormatSums wrote.
func ParseSums(data []byte) (map[string]string, error) {
	out := map[string]string{}
	sc := bufio.NewScanner(bytes.NewReader(data))
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	for n := 1; sc.Scan(); n++ {
		line := sc.Text()
		if line == "" {
			continue
		}
		m := sumLineRE.FindStringSubmatch(line)
		if m == nil {
			return nil, fmt.Errorf("checksum line %d is not `<sha256>  <path>`", n)
		}
		p := m[3]
		if m[1] != "" {
			p = strings.NewReplacer(`\\`, `\`, `\n`, "\n").Replace(p)
		}
		out[p] = m[2]
	}
	return out, sc.Err()
}

// ReadRelease fetches the record of release id; a missing one matches fs.ErrNotExist.
func (s Store) ReadRelease(ctx context.Context, id string) (*ReleaseRecord, []byte, error) {
	p := ReleaseRecordPath(s.Root, id)
	raw, err := s.readFile(ctx, p, maxReleaseRecordSize)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil, err
		}
		return nil, nil, fmt.Errorf("read %s: %w", p, err)
	}
	r, err := ParseReleaseRecord(raw)
	if err != nil {
		return nil, raw, fmt.Errorf("%s: %w", p, err)
	}
	return r, raw, nil
}

// ListReleases returns the ids that have a record, oldest first.
func (s Store) ListReleases(ctx context.Context) ([]string, error) {
	dir := DirPath(s.Root) + "/" + ReleasesDir
	entries, err := s.C.List(ctx, dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("list %s: %w", dir, err)
	}
	var ids []string
	for _, e := range entries {
		if id, ok := strings.CutSuffix(e.Name, ".json"); ok && !e.IsDir && IsReleaseID(id) {
			ids = append(ids, id)
		}
	}
	sort.Strings(ids)
	return ids, nil
}

// WriteRelease writes .htaccess and the record of r, through temp names when runID is set.
func (s Store) WriteRelease(ctx context.Context, r *ReleaseRecord, runID string) error {
	return s.writeReleaseFile(ctx, ReleaseRecordPath(s.Root, r.ID), r.Encode(), runID)
}

// WriteReleaseSums stores the checksums of release id.
func (s Store) WriteReleaseSums(ctx context.Context, id string, raw []byte, runID string) error {
	return s.writeReleaseFile(ctx, ReleaseSumsPath(s.Root, id), raw, runID)
}

// ReadReleaseSums fetches the checksums of release id; a missing file matches fs.ErrNotExist.
func (s Store) ReadReleaseSums(ctx context.Context, id string) (map[string]string, error) {
	p := ReleaseSumsPath(s.Root, id)
	raw, err := s.readFile(ctx, p, maxSumsSize)
	if err != nil {
		return nil, err
	}
	sums, err := ParseSums(raw)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", p, err)
	}
	return sums, nil
}

// RemoveRelease deletes the record and checksums of release id; missing files are fine.
func (s Store) RemoveRelease(ctx context.Context, id string) error {
	for _, p := range []string{ReleaseRecordPath(s.Root, id), ReleaseSumsPath(s.Root, id)} {
		if err := s.C.Remove(ctx, p); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("remove %s: %w", p, err)
		}
	}
	return nil
}

func (s Store) writeReleaseFile(ctx context.Context, p string, raw []byte, runID string) error {
	if err := s.C.MkdirAll(ctx, path.Dir(p)); err != nil {
		return fmt.Errorf("create %s: %w", path.Dir(p), err)
	}
	if err := Put(ctx, s.C, strings.NewReader(Htaccess), HtaccessPath(s.Root), runID); err != nil {
		return fmt.Errorf("write %s/%s: %w", Dir, HtaccessFile, err)
	}
	if err := Put(ctx, s.C, bytes.NewReader(raw), p, runID); err != nil {
		return fmt.Errorf("write %s: %w", p, err)
	}
	return nil
}

// FindReleaseLeftovers lists what interrupted release runs left: staging
// folders in releases/ and temp links next to current.
func FindReleaseLeftovers(ctx context.Context, c remote.Client, root string) ([]remote.Entry, error) {
	var out []remote.Entry
	for _, dir := range []string{remote.Join(root, ReleasesDir), root} {
		entries, err := c.List(ctx, dir)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("list %s: %w", dir, err)
		}
		for _, e := range entries {
			if IsStaging(e.Name) || (IsLeftover(e.Name) && strings.HasPrefix(e.Name, "."+CurrentLink+".hoist-")) {
				out = append(out, e)
			}
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	return out, nil
}
