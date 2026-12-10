package meta

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"sort"
	"strings"
	"time"
)

// IncludesFile is the include manifest inside Dir (ADR 029): what hoist
// uploaded through include patterns, so vendor/ and dist/ compare locally.
const IncludesFile = "includes.json"

// IncludesSchema is the version of includes.json hoist writes.
const IncludesSchema = 1

// IncludesPath is where the include manifest lives below the remote root.
func IncludesPath(root string) string { return DirPath(root) + "/" + IncludesFile }

// maxIncludesSize caps how much of includes.json is read.
const maxIncludesSize = 64 << 20

// IncludeEntry is one file as hoist left it on the server.
type IncludeEntry struct {
	SHA256 string `json:"sha256"`
	Size   int64  `json:"size"`
	// ModTime is the server's time from a listing after the upload; zero when it gave none.
	ModTime time.Time `json:"mtime,omitzero"`
}

// Includes is .hoist/includes.json: per file below the remote root its
// content hash, per folder a tree hash over its children.
type Includes struct {
	Schema       int                     `json:"schema"`
	WrittenAt    time.Time               `json:"written_at"`
	HoistVersion string                  `json:"hoist_version,omitempty"`
	Files        map[string]IncludeEntry `json:"files"`
	// Dirs are tree hashes, recomputed from Files when read.
	Dirs map[string]string `json:"dirs"`
}

// NewIncludes returns an empty manifest.
func NewIncludes() *Includes {
	return &Includes{Schema: IncludesSchema, Files: map[string]IncludeEntry{}}
}

// Clone copies the manifest; nil stays nil.
func (m *Includes) Clone() *Includes {
	if m == nil {
		return nil
	}
	c := *m
	c.Files = make(map[string]IncludeEntry, len(m.Files))
	for k, v := range m.Files {
		c.Files[k] = v
	}
	c.Dirs = nil
	return &c
}

// Lookup returns the entry for a path; a nil manifest has none.
func (m *Includes) Lookup(rel string) (IncludeEntry, bool) {
	if m == nil {
		return IncludeEntry{}, false
	}
	e, ok := m.Files[rel]
	return e, ok
}

// Encode renders the manifest with fresh tree hashes.
func (m *Includes) Encode() []byte {
	m.Schema = IncludesSchema
	sums := make(map[string]string, len(m.Files))
	for p, e := range m.Files {
		sums[p] = e.SHA256
	}
	m.Dirs = TreeHashes(sums)
	b, _ := json.MarshalIndent(m, "", " ")
	return append(b, '\n')
}

// ParseIncludes decodes includes.json and recomputes the tree hashes.
func ParseIncludes(data []byte) (*Includes, error) {
	var m Includes
	if err := json.NewDecoder(bytes.NewReader(data)).Decode(&m); err != nil {
		return nil, fmt.Errorf("invalid include manifest: %w", err)
	}
	if m.Schema < 1 {
		return nil, errors.New("invalid include manifest: missing schema")
	}
	if m.Schema > IncludesSchema {
		return nil, fmt.Errorf("include manifest schema %d is newer than this hoist understands", m.Schema)
	}
	sums := make(map[string]string, len(m.Files))
	for p, e := range m.Files {
		if p == "" || p == "." || p == ".." || strings.HasPrefix(p, "/") || strings.HasPrefix(p, "../") || path.Clean(p) != p || IsReserved(p) {
			return nil, fmt.Errorf("invalid include manifest: bad path %q", p)
		}
		if _, err := hex.DecodeString(e.SHA256); err != nil || len(e.SHA256) != 64 {
			return nil, fmt.Errorf("invalid include manifest: bad sha256 for %s", p)
		}
		sums[p] = e.SHA256
	}
	if m.Files == nil {
		m.Files = map[string]IncludeEntry{}
	}
	m.Dirs = TreeHashes(sums)
	return &m, nil
}

// TreeHashes returns a tree hash for every folder of the given files (rel
// path → hex sha256), "." for the root. A folder's hash covers its children
// by name: files by content hash, folders by their own tree hash.
func TreeHashes(files map[string]string) map[string]string {
	children := map[string][]string{}
	dirs := map[string]bool{".": true}
	for p, sum := range files {
		dir := path.Dir(p)
		children[dir] = append(children[dir], "f "+path.Base(p)+"\x00"+sum)
		for d := dir; d != "."; d = path.Dir(d) {
			dirs[d] = true
		}
	}
	// Deepest folders first, so a parent sees its children's hashes.
	order := make([]string, 0, len(dirs))
	for d := range dirs {
		order = append(order, d)
	}
	sort.Slice(order, func(i, j int) bool {
		di, dj := depth(order[i]), depth(order[j])
		if di != dj {
			return di > dj
		}
		return order[i] < order[j]
	})
	out := make(map[string]string, len(order))
	for _, d := range order {
		lines := children[d]
		sort.Strings(lines)
		h := sha256.New()
		for _, l := range lines {
			h.Write([]byte(l + "\n"))
		}
		out[d] = hex.EncodeToString(h.Sum(nil))
		if d != "." {
			parent := path.Dir(d)
			children[parent] = append(children[parent], "d "+path.Base(d)+"\x00"+out[d])
		}
	}
	return out
}

func depth(d string) int {
	if d == "." {
		return 0
	}
	return strings.Count(d, "/") + 1
}
