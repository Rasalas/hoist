// Package gitdiff lists files changed between a base ref and HEAD.
package gitdiff

import (
	"bytes"
	"errors"
	"fmt"
	"os/exec"
	"sort"
	"strconv"
	"strings"
)

// Kind is a change type letter: A, M, D or R.
type Kind byte

const (
	Added    Kind = 'A'
	Modified Kind = 'M'
	Deleted  Kind = 'D'
	Renamed  Kind = 'R'
)

func (k Kind) String() string { return string(k) }

// Change is one changed path, relative to the repository root with slashes.
type Change struct {
	Kind    Kind
	Path    string // new path for renames
	OldPath string // only for renames
}

// Range is the resolved comparison.
type Range struct {
	BaseRef string // what the user or the default picked, e.g. origin/main
	Base    string // merge-base commit
	Head    string // HEAD commit
	Commits int    // commits in Base..HEAD
}

// Short returns an abbreviated commit id.
func Short(sha string) string {
	if len(sha) > 7 {
		return sha[:7]
	}
	return sha
}

// Repo runs git in a working tree.
type Repo struct {
	Root string
}

// Open finds the repository containing dir.
func Open(dir string) (*Repo, error) {
	out, err := git(dir, "rev-parse", "--show-toplevel")
	if err != nil {
		return nil, fmt.Errorf("not a git repository: %w", err)
	}
	return &Repo{Root: strings.TrimSpace(out)}, nil
}

// ErrNoBase means no default base branch exists.
var ErrNoBase = errors.New("no origin/main, origin/master, main or master branch; pass --since")

// DefaultBase returns the first existing of origin/main, origin/master, main, master.
func (r *Repo) DefaultBase() (string, error) {
	for _, ref := range []string{"origin/main", "origin/master", "main", "master"} {
		if _, err := git(r.Root, "rev-parse", "--verify", "--quiet", ref+"^{commit}"); err == nil {
			return ref, nil
		}
	}
	return "", ErrNoBase
}

// Resolve computes the merge-base of since (or the default base) and HEAD.
func (r *Repo) Resolve(since string) (Range, error) {
	if since == "" {
		var err error
		if since, err = r.DefaultBase(); err != nil {
			return Range{}, err
		}
	}
	head, err := git(r.Root, "rev-parse", "--verify", "HEAD^{commit}")
	if err != nil {
		return Range{}, errors.New("HEAD has no commits yet")
	}
	if _, err := git(r.Root, "rev-parse", "--verify", "--quiet", since+"^{commit}"); err != nil {
		return Range{}, fmt.Errorf("unknown ref %q", since)
	}
	base, err := git(r.Root, "merge-base", since, "HEAD")
	if err != nil {
		return Range{}, fmt.Errorf("no common ancestor of %s and HEAD", since)
	}
	rg := Range{BaseRef: since, Base: strings.TrimSpace(base), Head: strings.TrimSpace(head)}
	if n, err := git(r.Root, "rev-list", "--count", rg.Base+"..HEAD"); err == nil {
		rg.Commits, _ = strconv.Atoi(strings.TrimSpace(n))
	}
	return rg, nil
}

// Changes lists committed changes in rg. With uncommitted, staged, unstaged
// and untracked (not ignored) files are included as well.
func (r *Repo) Changes(rg Range, uncommitted bool) ([]Change, error) {
	args := []string{"diff", "--name-status", "-z", "-M", "--no-ext-diff", rg.Base}
	if !uncommitted {
		args = append(args, rg.Head)
	}
	out, err := git(r.Root, args...)
	if err != nil {
		return nil, err
	}
	changes, err := parseNameStatus(out)
	if err != nil {
		return nil, err
	}
	if uncommitted {
		untracked, err := r.Untracked()
		if err != nil {
			return nil, err
		}
		for _, p := range untracked {
			changes = append(changes, Change{Kind: Added, Path: p})
		}
	}
	sort.SliceStable(changes, func(i, j int) bool { return changes[i].Path < changes[j].Path })
	return changes, nil
}

// Untracked lists untracked files that are not ignored by git.
func (r *Repo) Untracked() ([]string, error) {
	out, err := git(r.Root, "ls-files", "--others", "--exclude-standard", "-z")
	if err != nil {
		return nil, err
	}
	return splitZ(out), nil
}

// Dirty lists paths with uncommitted changes, including untracked files.
func (r *Repo) Dirty() ([]string, error) {
	out, err := git(r.Root, "status", "--porcelain", "-z", "--untracked-files=all")
	if err != nil {
		return nil, err
	}
	var paths []string
	fields := splitZ(out)
	for i := 0; i < len(fields); i++ {
		if len(fields[i]) > 3 {
			paths = append(paths, fields[i][3:])
		}
		if strings.HasPrefix(fields[i], "R") || strings.HasPrefix(fields[i], "C") {
			i++ // rename entries carry the old path as an extra field
		}
	}
	sort.Strings(paths)
	return paths, nil
}

func parseNameStatus(out string) ([]Change, error) {
	f := splitZ(out)
	var changes []Change
	for i := 0; i < len(f); i++ {
		status := f[i]
		if status == "" {
			continue
		}
		next := func() (string, error) {
			i++
			if i >= len(f) {
				return "", fmt.Errorf("truncated git diff output after %q", status)
			}
			return f[i], nil
		}
		switch status[0] {
		case 'A', 'C':
			if status[0] == 'C' {
				if _, err := next(); err != nil { // source of the copy
					return nil, err
				}
			}
			p, err := next()
			if err != nil {
				return nil, err
			}
			changes = append(changes, Change{Kind: Added, Path: p})
		case 'M', 'T':
			p, err := next()
			if err != nil {
				return nil, err
			}
			changes = append(changes, Change{Kind: Modified, Path: p})
		case 'D':
			p, err := next()
			if err != nil {
				return nil, err
			}
			changes = append(changes, Change{Kind: Deleted, Path: p})
		case 'R':
			from, err := next()
			if err != nil {
				return nil, err
			}
			to, err := next()
			if err != nil {
				return nil, err
			}
			changes = append(changes, Change{Kind: Renamed, Path: to, OldPath: from})
		case 'U':
			p, _ := next()
			return nil, fmt.Errorf("unmerged path %s; resolve the conflict first", p)
		default:
			return nil, fmt.Errorf("unexpected git status %q", status)
		}
	}
	return changes, nil
}

func splitZ(s string) []string {
	s = strings.TrimSuffix(s, "\x00")
	if s == "" {
		return nil
	}
	return strings.Split(s, "\x00")
}

func git(dir string, args ...string) (string, error) {
	cmd := exec.Command("git", append([]string{"-C", dir, "-c", "core.quotepath=off"}, args...)...)
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(errb.String())
		if msg == "" {
			msg = err.Error()
		}
		return "", fmt.Errorf("git %s: %s", args[0], msg)
	}
	return out.String(), nil
}
