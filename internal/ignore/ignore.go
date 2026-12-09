// Package ignore implements gitignore-style path matching.
package ignore

import (
	"bufio"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

type rule struct {
	base    string // absolute directory the pattern is relative to
	re      *regexp.Regexp
	negate  bool
	dirOnly bool
}

// Matcher holds gitignore rules from several sources. Later rules win.
type Matcher struct {
	rules []rule
}

// AlwaysIgnored lists the names hoist never uploads, at any depth.
var AlwaysIgnored = []string{".git", ".vscode"}

// New returns a matcher with hoist's built-in rules relative to root.
func New(root string) *Matcher {
	m := &Matcher{}
	for _, name := range AlwaysIgnored {
		m.Add(root, name)
	}
	m.Add(root, "/hoist.toml")
	return m
}

// Add parses patterns relative to base.
func (m *Matcher) Add(base string, patterns ...string) {
	base = filepath.Clean(base)
	for _, p := range patterns {
		if r, ok := compile(base, p); ok {
			m.rules = append(m.rules, r)
		}
	}
}

// AddFile reads a gitignore-style file; patterns are relative to its directory.
// A missing file is not an error.
func (m *Matcher) AddFile(path string) error {
	f, err := os.Open(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	defer f.Close()
	base := filepath.Dir(path)
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		m.Add(base, sc.Text())
	}
	return sc.Err()
}

// Match reports whether the absolute path is ignored. A path is also ignored
// when any parent directory is.
func (m *Matcher) Match(abs string, isDir bool) bool {
	abs = filepath.Clean(abs)
	// Walk from the outermost parent inward; an ignored parent excludes everything below.
	var parents []string
	for d := filepath.Dir(abs); ; d = filepath.Dir(d) {
		parents = append(parents, d)
		if d == filepath.Dir(d) {
			break
		}
	}
	for i := len(parents) - 1; i >= 0; i-- {
		if m.matchOne(parents[i], true) {
			return true
		}
	}
	return m.matchOne(abs, isDir)
}

func (m *Matcher) matchOne(abs string, isDir bool) bool {
	ignored := false
	for _, r := range m.rules {
		rel, err := filepath.Rel(r.base, abs)
		if err != nil || rel == "." || strings.HasPrefix(rel, "..") {
			continue
		}
		if r.dirOnly && !isDir {
			continue
		}
		if r.re.MatchString(filepath.ToSlash(rel)) {
			ignored = !r.negate
		}
	}
	return ignored
}

func compile(base, p string) (rule, bool) {
	p = strings.TrimRight(p, "\r")
	// Trailing spaces are ignored unless escaped.
	for strings.HasSuffix(p, " ") && !strings.HasSuffix(p, `\ `) {
		p = p[:len(p)-1]
	}
	if p == "" || strings.HasPrefix(p, "#") {
		return rule{}, false
	}
	r := rule{base: base}
	if strings.HasPrefix(p, "!") {
		r.negate = true
		p = p[1:]
	} else if strings.HasPrefix(p, `\!`) || strings.HasPrefix(p, `\#`) {
		p = p[1:]
	}
	if strings.HasSuffix(p, "/") {
		r.dirOnly = true
		p = strings.TrimRight(p, "/")
	}
	if p == "" {
		return rule{}, false
	}
	anchored := strings.Contains(p, "/")
	p = strings.TrimPrefix(p, "/")
	var expr string
	if anchored {
		expr = "^" + translate(p) + "$"
	} else {
		expr = "^(?:.*/)?" + translate(p) + "$"
	}
	re, err := regexp.Compile(expr)
	if err != nil {
		return rule{}, false
	}
	r.re = re
	return r, true
}

// translate converts a glob to a regular expression body.
func translate(p string) string {
	var b strings.Builder
	for i := 0; i < len(p); i++ {
		c := p[i]
		switch {
		case c == '*' && strings.HasPrefix(p[i:], "**"):
			atStart := i == 0 || p[i-1] == '/'
			rest := p[i+2:]
			switch {
			case atStart && strings.HasPrefix(rest, "/"):
				b.WriteString("(?:.*/)?")
				i += 2 // also skip the slash
			case atStart && rest == "":
				b.WriteString(".*")
				i++
			default:
				b.WriteString("[^/]*")
				i++
			}
		case c == '*':
			b.WriteString("[^/]*")
		case c == '?':
			b.WriteString("[^/]")
		case c == '\\' && i+1 < len(p):
			i++
			b.WriteString(regexp.QuoteMeta(string(p[i])))
		case c == '[':
			end := strings.IndexByte(p[i+1:], ']')
			if end < 0 {
				b.WriteString(`\[`)
				continue
			}
			class := p[i+1 : i+1+end]
			if strings.HasPrefix(class, "!") {
				class = "^" + class[1:]
			}
			b.WriteString("[" + strings.ReplaceAll(class, `\`, `\\`) + "]")
			i += end + 1
		default:
			b.WriteString(regexp.QuoteMeta(string(c)))
		}
	}
	return b.String()
}
