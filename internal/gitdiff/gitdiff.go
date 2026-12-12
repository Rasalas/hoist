// Package gitdiff lists files changed between a base ref and HEAD.
package gitdiff

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/rasalas/hoist/internal/eol"
	"github.com/rasalas/hoist/internal/private"
	"github.com/rasalas/hoist/internal/realpath"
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
	Base    string // merge-base commit, or the exact base commit
	Head    string // HEAD commit
	Commits int    // commits in Base..HEAD
	Exact   bool   // Base is used as given, not as a merge-base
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
	return &Repo{Root: realpath.Dir(filepath.FromSlash(strings.TrimSpace(out)))}, nil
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

// ResolveExact compares the commit ref names directly with HEAD, without a
// merge-base, so the diff turns that exact tree into HEAD. label is shown as BaseRef.
func (r *Repo) ResolveExact(ref, label string) (Range, error) {
	head, err := git(r.Root, "rev-parse", "--verify", "HEAD^{commit}")
	if err != nil {
		return Range{}, errors.New("HEAD has no commits yet")
	}
	base, err := git(r.Root, "rev-parse", "--verify", "--quiet", ref+"^{commit}")
	if err != nil {
		return Range{}, fmt.Errorf("unknown commit %q", ref)
	}
	if label == "" {
		label = ref
	}
	rg := Range{BaseRef: label, Base: strings.TrimSpace(base), Head: strings.TrimSpace(head), Exact: true}
	if n, err := git(r.Root, "rev-list", "--count", rg.Base+"..HEAD"); err == nil {
		rg.Commits, _ = strconv.Atoi(strings.TrimSpace(n))
	}
	return rg, nil
}

// CommitBefore returns the last commit on the current branch before date,
// in any format git's --before accepts.
func (r *Repo) CommitBefore(date string) (string, error) {
	if strings.TrimSpace(date) == "" {
		return "", errors.New("empty date")
	}
	out, err := git(r.Root, "rev-list", "-1", "--before="+date, "HEAD")
	if err != nil {
		return "", err
	}
	sha := strings.TrimSpace(out)
	if sha == "" {
		return "", fmt.Errorf("no commit on the current branch before %q", date)
	}
	return sha, nil
}

// HasCommit reports whether sha names a commit in this repository.
func (r *Repo) HasCommit(sha string) bool {
	if sha == "" {
		return false
	}
	_, err := git(r.Root, "cat-file", "-e", sha+"^{commit}")
	return err == nil
}

// Describe returns "<short> <date> <subject>" for a commit.
func (r *Repo) Describe(sha string) string {
	out, err := git(r.Root, "log", "-1", "--format=%h %cs %s", sha)
	if err != nil {
		return Short(sha)
	}
	return strings.TrimSpace(out)
}

// Branch returns the checked-out branch, falling back to the CI's ref name
// (read with getenv) on a detached HEAD.
func (r *Repo) Branch(getenv func(string) string) string {
	if out, err := git(r.Root, "symbolic-ref", "--short", "-q", "HEAD"); err == nil {
		return strings.TrimSpace(out)
	}
	for _, env := range []string{"GITHUB_REF_NAME", "CI_COMMIT_REF_NAME"} {
		if v := getenv(env); v != "" {
			return v
		}
	}
	return ""
}

// TreeFile is a regular file in a commit.
type TreeFile struct {
	Path string // relative to the repository root
	Size int64
}

// Tree lists regular files in rev; symlinks and submodules are left out.
func (r *Repo) Tree(rev string) ([]TreeFile, error) {
	out, err := git(r.Root, "ls-tree", "-r", "-l", "-z", "--full-tree", rev)
	if err != nil {
		return nil, err
	}
	var files []TreeFile
	for _, rec := range splitZ(out) {
		meta, path, ok := strings.Cut(rec, "\t")
		if !ok {
			continue
		}
		f := strings.Fields(meta)
		if len(f) != 4 || f[1] != "blob" || f[0] == "120000" {
			continue
		}
		size, _ := strconv.ParseInt(f[3], 10, 64)
		files = append(files, TreeFile{Path: path, Size: size})
	}
	return files, nil
}

// Blobs reads file contents from commits through one `git cat-file --batch`.
type Blobs struct {
	cmd *exec.Cmd
	in  io.WriteCloser
	out *bufio.Reader
}

// OpenBlobs starts the reader. Close it when done.
func (r *Repo) OpenBlobs() (*Blobs, error) {
	cmd := exec.Command("git", "-C", r.Root, "cat-file", "--batch")
	in, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	return &Blobs{cmd: cmd, in: in, out: bufio.NewReader(out)}, nil
}

// Get returns the content of path at rev; ok is false when it does not exist there.
func (b *Blobs) Get(rev, path string) (data []byte, ok bool, err error) {
	if strings.ContainsAny(path, "\n\r") {
		return nil, false, fmt.Errorf("unsupported file name %q", path)
	}
	return b.read(rev + ":" + path)
}

// ByID returns the content of a blob.
func (b *Blobs) ByID(id string) ([]byte, error) {
	data, ok, err := b.read(id)
	if err == nil && !ok {
		err = fmt.Errorf("git has no file content %s", Short(id))
	}
	return data, err
}

func (b *Blobs) read(object string) (data []byte, ok bool, err error) {
	if _, err := fmt.Fprintln(b.in, object); err != nil {
		return nil, false, err
	}
	header, err := b.out.ReadString('\n')
	if err != nil {
		return nil, false, err
	}
	// "<rev>:<path> missing" repeats the path, which may contain spaces.
	if strings.HasSuffix(strings.TrimRight(header, "\n"), " missing") {
		return nil, false, nil
	}
	f := strings.Fields(header)
	if len(f) != 3 {
		return nil, false, fmt.Errorf("git cat-file: unexpected reply %q", strings.TrimSpace(header))
	}
	size, err := strconv.ParseInt(f[2], 10, 64)
	if err != nil {
		return nil, false, err
	}
	data = make([]byte, size+1) // content plus the trailing newline
	if _, err := io.ReadFull(b.out, data); err != nil {
		return nil, false, err
	}
	if f[1] != "blob" {
		return nil, false, nil
	}
	return data[:size], true, nil
}

// Close stops the reader.
func (b *Blobs) Close() error {
	_ = b.in.Close()
	return b.cmd.Wait()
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

// Tracked reports whether git tracks the file at the absolute path file.
func Tracked(file string) bool {
	_, err := git(filepath.Dir(file), "ls-files", "--error-unmatch", "--", filepath.Base(file))
	return err == nil
}

// Index modes git records for files (git ls-files -s).
const (
	ModeExecutable = "100755"
	ModeSymlink    = "120000"
)

// Modes maps each path in the index to its mode, such as ModeExecutable.
func (r *Repo) Modes() (map[string]string, error) {
	out, err := git(r.Root, "ls-files", "-s", "-z")
	if err != nil {
		return nil, err
	}
	m := map[string]string{}
	for _, rec := range splitZ(out) {
		meta, path, ok := strings.Cut(rec, "\t")
		if !ok {
			continue
		}
		mode, _, _ := strings.Cut(meta, " ")
		m[path] = mode
	}
	return m, nil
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

// UnifiedDiff renders a unified diff from a to b with git, labelled with the
// given names. Binary content yields git's "Binary files differ" line. Text
// is compared with LF line endings; a first line names them when they differ.
func UnifiedDiff(aLabel string, a []byte, bLabel string, b []byte) (string, error) {
	note := ""
	if da, db := eol.Of(a), eol.Of(b); da.Text() && db.Text() {
		sa, sb := da.Style(), db.Style()
		if sa != "" && sb != "" && sa != sb || eol.Only(a, b) {
			note = fmt.Sprintf("line endings: %s before, %s after", sa, sb)
		}
		a, b = eol.ToLF(a), eol.ToLF(b)
	}
	out, err := diffFiles(a, b, 3)
	if err != nil {
		return "", err
	}
	var lines []string
	for _, l := range strings.Split(out, "\n") {
		switch {
		case strings.HasPrefix(l, "diff --git "), strings.HasPrefix(l, "index "):
			continue
		case strings.HasPrefix(l, "--- "):
			l = "--- " + aLabel
		case strings.HasPrefix(l, "+++ "):
			l = "+++ " + bLabel
		case strings.HasPrefix(l, "Binary files "):
			l = fmt.Sprintf("Binary files %s and %s differ", aLabel, bLabel)
		}
		lines = append(lines, l)
	}
	if note != "" {
		lines = append([]string{note}, lines...)
	}
	return strings.TrimRight(strings.Join(lines, "\n"), "\n"), nil
}

// diffFiles is git diff --no-index of two contents.
func diffFiles(a, b []byte, context int) (string, error) {
	dir, err := private.MkdirTemp("", "hoist-diff-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(dir)
	for name, data := range map[string][]byte{"a": a, "b": b} {
		if err := private.WriteFile(filepath.Join(dir, name), data); err != nil {
			return "", err
		}
	}
	cmd := exec.Command("git", "-C", dir, "diff", "--no-index", "--no-color", "--no-ext-diff", fmt.Sprintf("-U%d", context), "a", "b")
	var out bytes.Buffer
	cmd.Stdout = &out
	err = cmd.Run()
	var ee *exec.ExitError
	if err != nil && !(errors.As(err, &ee) && ee.ExitCode() == 1) {
		return "", fmt.Errorf("git diff: %w", err)
	}
	return out.String(), nil
}

// Archive writes rev as a tar stream (git archive) to w.
func (r *Repo) Archive(ctx context.Context, rev string, w io.Writer) error {
	cmd := exec.CommandContext(ctx, "git", "-C", r.Root, "archive", "--format=tar", rev)
	var errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = w, &errb
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		msg := strings.TrimSpace(errb.String())
		if msg == "" {
			msg = err.Error()
		}
		return fmt.Errorf("git archive: %s", msg)
	}
	return nil
}
