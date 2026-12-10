package remotetest

import (
	"archive/tar"
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"path"
	"regexp"
	"sort"
	"strings"
	"sync"

	"github.com/rasalas/hoist/internal/remote"
)

// Shell answers the commands the releases strategy and the task runner
// send, on a ShellMem: the tool probe, sha256sum -c, cp -a, find, xargs rm,
// tar -xz, rm -rf and task scripts (sh -s).
type Shell struct {
	M *ShellMem
	// Missing tools: no sha256sum (shasum is used), no cp --reflink, no checksum tool at all.
	NoSha256sum, NoReflink, NoSum bool
	// FailCopy makes cp fail, as on a server without enough space.
	FailCopy bool
	// Task answers a task script: its command, folder and variables. nil succeeds silently.
	Task func(cmd, dir string, env map[string]string, out io.Writer) int

	mu    sync.Mutex
	Tasks []TaskCall // every task script, in order
}

// TaskCall is one task the shell ran.
type TaskCall struct {
	Command, Dir string
	Env          map[string]string
}

// NewShell attaches a shell to m.
func NewShell(m *ShellMem) *Shell {
	s := &Shell{M: m}
	m.Run = s.Run
	return s
}

var (
	cpRE      = regexp.MustCompile(`^cp -a( --reflink=auto)? (\S+) (\S+)$`)
	extractRE = regexp.MustCompile(`^mkdir -p (\S+) && tar -xzf - -C (\S+)$`)
)

// Run executes one command.
func (s *Shell) Run(ctx context.Context, cmd string, o remote.ExecOptions) (int, error) {
	out, errw := o.Stdout, o.Stderr
	if out == nil {
		out = io.Discard
	}
	if errw == nil {
		errw = io.Discard
	}
	dir := o.Dir
	switch {
	case strings.HasPrefix(cmd, "command -v sha256sum"):
		if !s.NoSum && !s.NoSha256sum {
			io.WriteString(out, "sha256sum\n")
		}
		if !s.NoSum {
			io.WriteString(out, "shasum\n")
		}
		io.WriteString(out, "tar\n")
		if !s.NoReflink {
			io.WriteString(out, "reflink\n")
		}
		return 0, nil
	case cmd == "sha256sum -c --quiet" || cmd == "shasum -a 256 -c --quiet":
		return s.checkSums(dir, o.Stdin, out), nil
	case cpRE.MatchString(cmd):
		m := cpRE.FindStringSubmatch(cmd)
		if s.FailCopy || (m[1] != "" && s.NoReflink) {
			io.WriteString(errw, "cp: No space left on device\n")
			return 1, nil
		}
		return s.copyTree(unquote(m[2]), unquote(m[3]), errw), nil
	case cmd == `find . \( -type f -o -type l \) -print0`:
		return s.find(dir, out), nil
	case cmd == "xargs -0 rm -rf --":
		b, _ := io.ReadAll(o.Stdin)
		for _, p := range strings.Split(string(b), "\x00") {
			if p != "" {
				s.removeAll(path.Join(dir, p))
			}
		}
		return 0, nil
	case extractRE.MatchString(cmd):
		m := extractRE.FindStringSubmatch(cmd)
		return s.extract(unquote(m[2]), o.Stdin, errw), nil
	case strings.HasPrefix(cmd, "rm -rf -- "):
		for _, p := range words(strings.TrimPrefix(cmd, "rm -rf -- ")) {
			s.removeAll(p)
		}
		return 0, nil
	case cmd == "sh -s":
		return s.script(o.Stdin, out), nil
	}
	return -1, fmt.Errorf("remotetest shell: unknown command %q", cmd)
}

func unquote(w string) string {
	ws := words(w)
	if len(ws) == 1 {
		return ws[0]
	}
	return w
}

// words splits a POSIX shell line into words, understanding single quotes.
func words(line string) []string {
	var out []string
	var cur strings.Builder
	in, started := false, false
	for i := 0; i < len(line); i++ {
		c := line[i]
		switch {
		case in && c == '\'':
			in = false
		case in:
			cur.WriteByte(c)
		case c == '\'':
			in, started = true, true
		case c == '\\' && i+1 < len(line):
			i++
			cur.WriteByte(line[i])
			started = true
		case c == ' ' || c == '\t':
			if started {
				out = append(out, cur.String())
				cur.Reset()
				started = false
			}
		default:
			cur.WriteByte(c)
			started = true
		}
	}
	if started {
		out = append(out, cur.String())
	}
	return out
}

func (s *Shell) checkSums(dir string, in io.Reader, out io.Writer) int {
	m := s.M
	m.mu.Lock()
	defer m.mu.Unlock()
	failed := 0
	sc := bufio.NewScanner(in)
	for sc.Scan() {
		sum, p, ok := strings.Cut(sc.Text(), "  ")
		if !ok {
			continue
		}
		b, exists := m.Files[m.real(path.Join(dir, p), true)]
		switch {
		case !exists:
			fmt.Fprintf(out, "%s: FAILED open or read\n", p)
			failed++
		case hexSum(b) != sum:
			fmt.Fprintf(out, "%s: FAILED\n", p)
			failed++
		}
	}
	if failed > 0 {
		return 1
	}
	return 0
}

func hexSum(b []byte) string {
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

// copyTree copies a folder with its files, links and folders.
func (s *Shell) copyTree(from, to string, errw io.Writer) int {
	m := s.M
	m.mu.Lock()
	defer m.mu.Unlock()
	from, to = m.real(from, true), clean(to)
	if !m.Dirs[from] {
		fmt.Fprintf(errw, "cp: %s: No such file or directory\n", from)
		return 1
	}
	if m.exists(to) {
		fmt.Fprintf(errw, "cp: %s exists\n", to)
		return 1
	}
	move := func(p string) (string, bool) {
		if p == from {
			return to, true
		}
		if strings.HasPrefix(p, from+"/") {
			return to + p[len(from):], true
		}
		return "", false
	}
	m.Dirs[to] = true
	for p := range keys(m.Dirs) {
		if n, ok := move(p); ok {
			m.Dirs[n] = true
		}
	}
	for p, b := range m.Files {
		if n, ok := move(p); ok {
			m.Files[n] = append([]byte(nil), b...)
			m.Times[n] = m.Times[p]
		}
	}
	for p, t := range m.Links {
		if n, ok := move(p); ok {
			m.Links[n] = t
		}
	}
	return 0
}

func (s *Shell) find(dir string, out io.Writer) int {
	m := s.M
	m.mu.Lock()
	defer m.mu.Unlock()
	dir = m.real(dir, true)
	var found []string
	for p := range m.Files {
		if strings.HasPrefix(p, dir+"/") {
			found = append(found, "./"+p[len(dir)+1:])
		}
	}
	for p := range m.Links {
		if strings.HasPrefix(p, dir+"/") {
			found = append(found, "./"+p[len(dir)+1:])
		}
	}
	sort.Strings(found)
	for _, p := range found {
		io.WriteString(out, p+"\x00")
	}
	return 0
}

// removeAll removes p with everything below it; a link is removed, not followed.
func (s *Shell) removeAll(p string) {
	m := s.M
	m.mu.Lock()
	defer m.mu.Unlock()
	p = m.real(p, false)
	if _, ok := m.Links[p]; ok {
		delete(m.Links, p)
		return
	}
	below := func(q string) bool { return q == p || strings.HasPrefix(q, p+"/") }
	for q := range m.Files {
		if below(q) {
			delete(m.Files, q)
			delete(m.Times, q)
		}
	}
	for q := range m.Links {
		if below(q) {
			delete(m.Links, q)
		}
	}
	for q := range m.Dirs {
		if below(q) {
			delete(m.Dirs, q)
		}
	}
}

func (s *Shell) extract(dir string, in io.Reader, errw io.Writer) int {
	gz, err := gzip.NewReader(in)
	if err != nil {
		fmt.Fprintln(errw, "tar:", err)
		return 2
	}
	tr := tar.NewReader(gz)
	m := s.M
	m.mu.Lock()
	defer m.mu.Unlock()
	base := m.real(dir, true)
	m.Dirs[base] = true
	for d := path.Dir(base); d != "." && d != "/"; d = path.Dir(d) {
		m.Dirs[d] = true
	}
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return 0
		}
		if err != nil {
			fmt.Fprintln(errw, "tar:", err)
			return 2
		}
		p := path.Join(base, h.Name)
		switch h.Typeflag {
		case tar.TypeDir:
			m.Dirs[p] = true
		case tar.TypeReg:
			b, err := io.ReadAll(tr)
			if err != nil {
				fmt.Fprintln(errw, "tar:", err)
				return 2
			}
			delete(m.Links, p)
			m.put(p, b)
		}
	}
}

// script runs a task script: exports, a cd and exec sh -c '<command>'.
func (s *Shell) script(in io.Reader, out io.Writer) int {
	b, _ := io.ReadAll(in)
	call := TaskCall{Env: map[string]string{}}
	for _, l := range strings.Split(string(b), "\n") {
		switch {
		case strings.HasPrefix(l, "export "):
			k, v, _ := strings.Cut(strings.TrimPrefix(l, "export "), "=")
			call.Env[k] = unquote(v)
		case strings.HasPrefix(l, "cd "):
			call.Dir = words(strings.TrimSuffix(strings.TrimPrefix(l, "cd "), " || exit 125"))[0]
		case strings.HasPrefix(l, "exec sh -c "):
			call.Command = words(strings.TrimSuffix(strings.TrimPrefix(l, "exec sh -c "), " </dev/null 2>&1"))[0]
		}
	}
	s.mu.Lock()
	s.Tasks = append(s.Tasks, call)
	task := s.Task
	s.mu.Unlock()
	if task == nil {
		return 0
	}
	return task(call.Command, call.Dir, call.Env, out)
}

// TaskCommands lists the commands of the tasks run so far.
func (s *Shell) TaskCommands() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []string
	for _, t := range s.Tasks {
		out = append(out, t.Command)
	}
	return out
}

// Link returns the target of a symlink and whether it exists.
func (m *ShellMem) Link(p string) (string, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	t, ok := m.Links[m.real(p, false)]
	return t, ok
}

// HasDir reports whether the folder exists.
func (m *ShellMem) HasDir(p string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.Dirs[m.real(p, true)]
}

// Bytes is a file's content (following links); nil when missing.
func (m *ShellMem) Bytes(p string) []byte {
	m.mu.Lock()
	defer m.mu.Unlock()
	b, ok := m.Files[m.real(p, true)]
	if !ok {
		return nil
	}
	return bytes.Clone(b)
}
