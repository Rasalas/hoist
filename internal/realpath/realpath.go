// Package realpath resolves symbolic links in local paths, so a project
// reached through a link (macOS /var → /private/var, a linked project
// folder) gets the same paths as git reports for it.
package realpath

import "path/filepath"

// Dir resolves every link in dir; a missing dir resolves its existing parents.
func Dir(dir string) string {
	dir = filepath.Clean(dir)
	if r, err := filepath.EvalSymlinks(dir); err == nil {
		return r
	}
	return parents(dir)
}

// Path resolves the links in the folders above p but not p itself: a link
// in a project stays a link. p need not exist (a deleted file).
func Path(p string) string { return parents(filepath.Clean(p)) }

// parents resolves the folders above p, from the nearest one that exists.
func parents(p string) string {
	dir, base := filepath.Split(p)
	dir = filepath.Clean(dir)
	if dir == p || base == "" {
		return p
	}
	if r, err := filepath.EvalSymlinks(dir); err == nil {
		return filepath.Join(r, base)
	}
	return filepath.Join(parents(dir), base)
}
