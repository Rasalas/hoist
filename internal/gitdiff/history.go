package gitdiff

import (
	"bytes"
	"errors"
	"fmt"
	"os/exec"
	"slices"
	"strings"
)

// TreeEntry is a path in a commit: its mode and object id.
type TreeEntry struct{ Mode, ID string }

// Regular reports whether the entry is a file, not a symlink or submodule.
func (e TreeEntry) Regular() bool { return strings.HasPrefix(e.Mode, "100") }

// Entries lists every path in rev, symlinks and submodules included.
func (r *Repo) Entries(rev string) (map[string]TreeEntry, error) {
	out, err := git(r.Root, "ls-tree", "-r", "-z", "--full-tree", rev)
	if err != nil {
		return nil, err
	}
	m := map[string]TreeEntry{}
	for _, rec := range splitZ(out) {
		meta, path, ok := strings.Cut(rec, "\t")
		if f := strings.Fields(meta); ok && len(f) == 3 {
			m[path] = TreeEntry{Mode: f[0], ID: f[2]}
		}
	}
	return m, nil
}

// Versions lists the blobs that regular files had in any commit reachable
// from revs, newest first, for the paths keep accepts. dir limits the search
// to a folder of the repository ("" or ".": all of it). A shallow clone
// knows only the versions it fetched.
func (r *Repo) Versions(revs []string, dir string, keep func(path string) bool) (map[string][]string, error) {
	list, err := git(r.Root, append([]string{"rev-list"}, revs...)...)
	if err != nil {
		return nil, err
	}
	// Plumbing, so no diff or log setting of the user changes the output.
	// -c shows what a merge commit itself changed.
	args := []string{"-C", r.Root, "--literal-pathspecs", "diff-tree", "--stdin", "-r", "--root", "-c", "--raw", "-z", "--no-abbrev", "--no-renames", "--no-commit-id", "--"}
	if dir != "" && dir != "." {
		args = append(args, dir)
	}
	cmd := exec.Command("git", args...)
	var out, errb bytes.Buffer
	cmd.Stdin, cmd.Stdout, cmd.Stderr = strings.NewReader(list), &out, &errb
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("git diff-tree: %s", strings.TrimSpace(errb.String()+" "+err.Error()))
	}
	versions := map[string][]string{}
	kept := map[string]bool{}
	f := splitZ(out.String())
	for i := 0; i+1 < len(f); i += 2 {
		// ":<old mode> <new mode> <old id> <new id> <status>"; a merge has one more colon, mode and id per parent.
		parents := len(f[i]) - len(strings.TrimLeft(f[i], ":"))
		cols := strings.Fields(f[i][parents:])
		if parents == 0 || len(cols) != 2*parents+3 {
			return nil, errors.New("git diff-tree: unexpected output")
		}
		p := f[i+1]
		k, known := kept[p]
		if !known {
			k = keep(p)
			kept[p] = k
		}
		if !k {
			continue
		}
		e := TreeEntry{Mode: cols[parents], ID: cols[2*parents+1]}
		if e.Regular() && !slices.Contains(versions[p], e.ID) {
			versions[p] = append(versions[p], e.ID)
		}
	}
	return versions, nil
}
