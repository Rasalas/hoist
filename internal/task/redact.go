package task

import (
	"sort"
	"strings"
	"sync"
)

// Mask replaces a secret in output.
const Mask = "********"

// Redactor masks the secrets a run resolved in everything it shows or logs.
// A nil Redactor masks nothing.
type Redactor struct {
	mu   sync.Mutex
	vals []string
}

// Add registers secret values; empty ones are ignored.
func (r *Redactor) Add(vals ...string) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, v := range vals {
		if v != "" && !contains(r.vals, v) {
			r.vals = append(r.vals, v)
		}
	}
	// Longest first, so a secret containing another is masked whole.
	sort.SliceStable(r.vals, func(i, j int) bool { return len(r.vals[i]) > len(r.vals[j]) })
}

// Redact masks every registered value in s.
func (r *Redactor) Redact(s string) string {
	if r == nil {
		return s
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, v := range r.vals {
		s = strings.ReplaceAll(s, v, Mask)
	}
	return s
}

// RedactAll masks every string of ss in place and returns it.
func (r *Redactor) RedactAll(ss []string) []string {
	for i, s := range ss {
		ss[i] = r.Redact(s)
	}
	return ss
}

func contains(ss []string, v string) bool {
	for _, s := range ss {
		if s == v {
			return true
		}
	}
	return false
}
