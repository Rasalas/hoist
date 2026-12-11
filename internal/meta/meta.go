// Package meta owns hoist's own files on the server: the .hoist/ folder
// below the remote root (deploy marker, .htaccess) and the temp names that
// runs upload to. Nothing else names or writes them (ADR 023).
package meta

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/rasalas/hoist/internal/remote"
)

// Dir is hoist's folder below the remote root (and in the project).
const Dir = ".hoist"

// Files inside Dir on the server.
const (
	MarkerFile   = "deployed.json"
	HtaccessFile = ".htaccess"
)

// DirPath is .hoist/ below the remote root.
func DirPath(root string) string { return remote.Join(root, Dir) }

// MarkerPath is where the deploy marker lives below the remote root.
func MarkerPath(root string) string { return remote.Join(root, Dir+"/"+MarkerFile) }

// HtaccessPath denies web access to the marker folder on Apache.
func HtaccessPath(root string) string { return remote.Join(root, Dir+"/"+HtaccessFile) }

// Htaccess blocks web access on Apache 2.2 and 2.4.
const Htaccess = `# Written by hoist: deploy metadata is not for the web.
<IfModule mod_authz_core.c>
  Require all denied
</IfModule>
<IfModule !mod_authz_core.c>
  Order allow,deny
  Deny from all
</IfModule>
`

// MarkerSchema is the version of deployed.json hoist writes.
const MarkerSchema = 1

// Marker is .hoist/deployed.json on the server: what was deployed last.
type Marker struct {
	Schema       int       `json:"schema"`
	Commit       string    `json:"commit"`
	Branch       string    `json:"branch,omitempty"`
	DeployedAt   time.Time `json:"deployed_at"`
	User         string    `json:"user,omitempty"`
	HoistVersion string    `json:"hoist_version"`
	Target       string    `json:"target"`
	// Uncommitted is set when working-tree edits that differ from Commit were uploaded.
	Uncommitted bool `json:"uncommitted,omitempty"`
	// Backup is the backup id on the machine that deployed.
	Backup string `json:"backup,omitempty"`
	// Mark is set by hoist mark: "verified", or "forced" when files did not match.
	Mark string `json:"mark,omitempty"`
	// Release is the release current points at, on release targets (ADR 035).
	Release string `json:"release,omitempty"`
	// Overlay lists the paths below the remote root whose content was
	// uploaded uncommitted (ADR 036), or that an uncommitted release carries.
	Overlay []string `json:"overlay,omitempty"`
	// OverlayFiles is what hoist uploaded to each Overlay path, for the drift check.
	OverlayFiles map[string]OverlayFile `json:"overlay_files,omitempty"`
}

// OverlayFile is the content of an Overlay path as uploaded.
type OverlayFile struct {
	SHA256 string `json:"sha256"`
	Size   int64  `json:"size"`
}

// OverlayEntries returns the recorded overlay by path; entries without a
// recorded file are zero. Paths that do not name a file below the root are skipped.
func (m *Marker) OverlayEntries() map[string]OverlayFile {
	out := map[string]OverlayFile{}
	if m == nil {
		return out
	}
	for _, p := range m.Overlay {
		if !ValidRel(p) {
			continue
		}
		e := m.OverlayFiles[p]
		if len(e.SHA256) != 64 {
			e = OverlayFile{}
		}
		out[p] = e
	}
	return out
}

// SetOverlay records the overlay; Uncommitted follows it.
func (m *Marker) SetOverlay(entries map[string]OverlayFile) {
	m.Overlay, m.OverlayFiles = nil, nil
	for p, e := range entries {
		m.Overlay = append(m.Overlay, p)
		if e.SHA256 != "" {
			if m.OverlayFiles == nil {
				m.OverlayFiles = map[string]OverlayFile{}
			}
			m.OverlayFiles[p] = e
		}
	}
	sort.Strings(m.Overlay)
	m.Uncommitted = len(m.Overlay) > 0
}

// ValidRel reports whether p is a clean slash path below the remote root
// that is not hoist's own.
func ValidRel(p string) bool {
	return p != "" && p != "." && p != ".." && !strings.HasPrefix(p, "/") && !strings.HasPrefix(p, "../") && path.Clean(p) == p && !IsReserved(p)
}

var commitRE = regexp.MustCompile(`^([0-9a-f]{40}|[0-9a-f]{64})$`)

// Encode renders the marker as indented JSON.
func (m *Marker) Encode() []byte {
	b, _ := json.MarshalIndent(m, "", "  ")
	return append(b, '\n')
}

// ParseMarker decodes and checks deployed.json.
func ParseMarker(data []byte) (*Marker, error) {
	var m Marker
	dec := json.NewDecoder(bytes.NewReader(data))
	if err := dec.Decode(&m); err != nil {
		return nil, fmt.Errorf("invalid deploy marker: %w", err)
	}
	if m.Schema < 1 {
		return nil, errors.New("invalid deploy marker: missing schema")
	}
	if !commitRE.MatchString(m.Commit) {
		return nil, fmt.Errorf("invalid deploy marker: commit %q is not a full hash", m.Commit)
	}
	return &m, nil
}

// NewRunID returns a random id shared by the temp files of one run.
func NewRunID() string {
	var b [4]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

// TempName is the hidden name a file is uploaded to before it is renamed into place.
func TempName(remotePath, runID string) string {
	dir, base := path.Split(remotePath)
	return dir + "." + base + ".hoist-" + runID + ".tmp"
}

// AsideName is where Replace moves a file the server will not rename over.
func AsideName(remotePath, runID string) string { return TempName(remotePath, runID) + ".bak" }

var leftoverRE = regexp.MustCompile(`^\..+\.hoist-[0-9a-f]+\.tmp(\.bak)?$`)

// IsLeftover reports whether name is a temp or set-aside file of an
// interrupted run, or a PHP agent script or agent file one left behind.
func IsLeftover(name string) bool {
	return leftoverRE.MatchString(name) || IsOpcacheScript(name) || IsAgentScript(name) || IsAgentFile(name)
}

var opcacheRE = regexp.MustCompile(`^hoist-opcache-[0-9a-f]{32}\.php$`)

// OpcacheScript is the single-use script that resets OPcache through the
// site (ADR 042); id is 32 random hex digits.
func OpcacheScript(dir, id string) string { return remote.Join(dir, "hoist-opcache-"+id+".php") }

// IsOpcacheScript reports whether name is an OPcache script of hoist
// before ADR 052 (ADR 042), so clean still finds one an old run left.
func IsOpcacheScript(name string) bool { return opcacheRE.MatchString(name) }

var (
	agentRE     = regexp.MustCompile(`^hoist-agent-[0-9a-f]{32}\.php$`)
	agentFileRE = regexp.MustCompile(`^hoist-agent-[0-9a-f]{32}\.(key|seq|status|tmp)$`)
)

// AgentScript is the temporary PHP agent in the web root (ADR 052); id is
// 32 random hex digits. It must end in .php to run.
func AgentScript(webRoot, id string) string { return remote.Join(webRoot, "hoist-agent-"+id+".php") }

// IsAgentScript reports whether name is such a script.
func IsAgentScript(name string) bool { return agentRE.MatchString(name) }

// Files the agent keeps in .hoist/ below the remote root.
const (
	AgentKey    = "key"    // the signing key, when the script lies in public_dir
	AgentSeq    = "seq"    // the last sequence number it accepted
	AgentStatus = "status" // the running or last task's state and output tail
	AgentTemp   = "tmp"    // the status while it is written
)

// AgentFile is one of the agent's files in .hoist/.
func AgentFile(root, id, kind string) string {
	return DirPath(root) + "/hoist-agent-" + id + "." + kind
}

// AgentFiles are all files agent id may leave in .hoist/.
func AgentFiles(root, id string) []string {
	return []string{AgentFile(root, id, AgentKey), AgentFile(root, id, AgentSeq), AgentFile(root, id, AgentStatus), AgentFile(root, id, AgentTemp)}
}

// IsAgentFile reports whether name is one of them.
func IsAgentFile(name string) bool { return agentFileRE.MatchString(name) }

var docrootAsideRE = regexp.MustCompile(`^.+\.hoist-old-[0-9a-f]+$`)

// DocrootAside is where hoist docroot keeps the web folder it replaced by a
// link (ADR 041), next to it.
func DocrootAside(docroot, runID string) string { return docroot + ".hoist-old-" + runID }

// IsDocrootAside reports whether name is such a folder of docroot base.
func IsDocrootAside(base, name string) bool {
	return strings.HasPrefix(name, base+".hoist-old-") && docrootAsideRE.MatchString(name)
}

// IsReserved reports whether a slash-separated path belongs to hoist: it
// lies in a .hoist folder or a staging release folder, or is a leftover
// temp file. Runs never deploy, edit, snapshot or report such paths as the
// site's files.
func IsReserved(p string) bool {
	for _, seg := range strings.Split(path.Clean(p), "/") {
		if seg == Dir || IsStaging(seg) {
			return true
		}
	}
	return IsLeftover(path.Base(p))
}
