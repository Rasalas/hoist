// Package casefold names local copies of server files so that paths which
// differ only in letter case or Unicode normalization do not collide on
// case-insensitive disks (ADR 025). Backups and snapshots use it.
package casefold

import (
	"crypto/sha256"
	"encoding/hex"
	"path"
	"path/filepath"
	"strings"

	"golang.org/x/text/unicode/norm"
)

// Names returns, for each slash-separated path relative to a root, where its
// copy goes below a local folder: "files/<path>", or "case/<sha256 of path>"
// when an earlier path (or one of its folders) folds to the same name or the
// path is no local name here (filepath.IsLocal).
func Names(rels []string) []string {
	out := make([]string, len(rels))
	files, dirs := map[string]bool{}, map[string]bool{}
	for i, rel := range rels {
		key := Fold(rel)
		clash := files[key] || dirs[key]
		for d := path.Dir(key); d != "." && d != "/" && !clash; d = path.Dir(d) {
			clash = files[d]
		}
		clean := strings.TrimPrefix(path.Clean("/"+rel), "/")
		// A server name like `..\x` would leave the folder on Windows.
		if clash || !filepath.IsLocal(filepath.FromSlash(clean)) {
			sum := sha256.Sum256([]byte(rel))
			out[i] = "case/" + hex.EncodeToString(sum[:])
			continue
		}
		out[i] = "files/" + clean
		files[key] = true
		for d := path.Dir(key); d != "." && d != "/"; d = path.Dir(d) {
			dirs[d] = true
		}
	}
	return out
}

// Fold is how a case-insensitive, normalization-insensitive disk (APFS, NTFS) sees a path.
func Fold(rel string) string { return strings.ToLower(norm.NFC.String(rel)) }
