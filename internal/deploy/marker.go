package deploy

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"regexp"
	"time"

	"github.com/rasalas/hoist/internal/remote"
)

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
}

// MarkerPath is where the marker lives below the remote root.
func MarkerPath(root string) string { return remote.Join(root, ".hoist/deployed.json") }

// HtaccessPath denies web access to the marker folder on Apache.
func HtaccessPath(root string) string { return remote.Join(root, ".hoist/.htaccess") }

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

// ReadMarker fetches the marker. A missing marker returns nil without error;
// raw holds the file as stored so a rollback can put it back unchanged.
func ReadMarker(ctx context.Context, c remote.Client, root string) (m *Marker, raw []byte, err error) {
	p := MarkerPath(root)
	if _, err := c.Stat(ctx, p); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil, nil
		}
		return nil, nil, fmt.Errorf("check %s: %w", p, err)
	}
	var buf bytes.Buffer
	if err := c.Download(ctx, p, &buf, 1<<20); err != nil {
		return nil, nil, fmt.Errorf("read %s: %w", p, err)
	}
	m, err = ParseMarker(buf.Bytes())
	if err != nil {
		return nil, buf.Bytes(), fmt.Errorf("%s: %w", p, err)
	}
	return m, buf.Bytes(), nil
}
