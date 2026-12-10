package deploy

import (
	"path/filepath"

	"github.com/rasalas/hoist/internal/ignore"
)

// RiskyPatterns are files that rarely belong on a web server and often leak
// data or secrets when they are served (ADR 033), in gitignore syntax.
func RiskyPatterns() []string {
	return []string{
		"*.sql", "*.sqlite", "*.sqlite3", ".env*", "*.log", "*.bak", "*~",
		"*.zip", "*.tar", "*.tar.*", "*.tgz", "*.gz",
		"phpinfo.php", "tests/",
		"docker-compose*.yml", "docker-compose*.yaml", "Dockerfile",
		".DS_Store", "*.pem", "id_*",
	}
}

type riskRule struct {
	pattern string
	m       *ignore.Matcher
}

// riskRules match risky files; target rules also apply to include files.
type riskRules struct {
	builtin, target []riskRule
	allow           *ignore.Matcher
}

func newRiskRules(local string, extra, allow []string) riskRules {
	compile := func(patterns []string) []riskRule {
		var out []riskRule
		for _, p := range patterns {
			m := &ignore.Matcher{}
			m.Add(local, p)
			out = append(out, riskRule{pattern: p, m: m})
		}
		return out
	}
	r := riskRules{builtin: compile(RiskyPatterns()), target: compile(extra), allow: &ignore.Matcher{}}
	r.allow.Add(local, allow...)
	return r
}

// Risk names the pattern that makes the file at abs risky, or "". Include
// files skip hoist's own list: dependency trees are full of tests/ and
// archives, and leaving parts out would break them.
func (m *Mapper) Risk(abs string) string {
	abs = filepath.Clean(abs)
	if m.risky.allow.Match(abs, false) {
		return ""
	}
	rules := m.risky.target
	if !m.Included(abs) {
		rules = append(append([]riskRule{}, m.risky.builtin...), rules...)
	}
	for _, r := range rules {
		if r.m.Match(abs, false) {
			return r.pattern
		}
	}
	return ""
}
