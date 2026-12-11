package config

import (
	"errors"
	"fmt"
	"os"
	"regexp"
	"strconv"
	"strings"
)

// ErrNoTable means the file has no [targets.<name>] table to edit.
var ErrNoTable = errors.New("no such target table")

var tlsServerNameLine = regexp.MustCompile(`^\s*tls_server_name\s*=`)

// SetTLSServerName sets tls_server_name in the [targets.<target>] table of
// the TOML file at path and keeps everything else as written. It returns
// ErrNoTable when the file does not define that table.
func SetTLSServerName(path, target, name string) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	lines := strings.SplitAfter(string(data), "\n")
	start := -1
	for i, l := range lines {
		if isTargetHeader(l, target) {
			start = i
			break
		}
	}
	if start < 0 {
		return ErrNoTable
	}
	set := "tls_server_name = " + strconv.Quote(name) + "\n"
	last := start // the table's last key line; the new one goes after it
	for i := start + 1; i < len(lines); i++ {
		t := strings.TrimSpace(lines[i])
		if strings.HasPrefix(t, "[") {
			break
		}
		if tlsServerNameLine.MatchString(lines[i]) {
			lines[i] = set
			return writeTarget(path, lines, target, name)
		}
		if t != "" && !strings.HasPrefix(t, "#") {
			last = i
		}
	}
	if !strings.HasSuffix(lines[last], "\n") {
		lines[last] += "\n"
	}
	lines = append(lines[:last+1], append([]string{set}, lines[last+1:]...)...)
	return writeTarget(path, lines, target, name)
}

// TargetTable reports whether the TOML file at path has a
// [targets.<target>] table, and whether that table sets host.
func TargetTable(path, target string) (defined, host bool) {
	data, err := os.ReadFile(path)
	if err != nil {
		return false, false
	}
	for _, l := range strings.SplitAfter(string(data), "\n") {
		if isTargetHeader(l, target) {
			defined = true
			break
		}
	}
	if f, err := decodeStrict(data); err == nil && f.Targets[target] != nil {
		host = f.Targets[target].Host != ""
	}
	return defined, host
}

// isTargetHeader matches [targets.name], [targets."name"] and [targets.'name'].
func isTargetHeader(line, target string) bool {
	t := strings.TrimSpace(strings.SplitN(line, "#", 2)[0])
	if !strings.HasPrefix(t, "[") || strings.HasPrefix(t, "[[") || !strings.HasSuffix(t, "]") {
		return false
	}
	table, name, ok := strings.Cut(t[1:len(t)-1], ".")
	if !ok || strings.TrimSpace(table) != "targets" {
		return false
	}
	name = strings.TrimSpace(name)
	if uq, err := strconv.Unquote(name); err == nil {
		name = uq
	} else if len(name) >= 2 && name[0] == '\'' && name[len(name)-1] == '\'' {
		name = name[1 : len(name)-1]
	}
	return name == target
}

// writeTarget writes the edited file only when it still decodes and the
// target got the name.
func writeTarget(path string, lines []string, target, name string) error {
	out := strings.Join(lines, "")
	f, err := decodeStrict([]byte(out))
	if err != nil {
		return fmt.Errorf("the edited %s would not parse: %w", path, err)
	}
	if t := f.Targets[target]; t == nil || t.TLSServerName != name {
		return fmt.Errorf("could not set tls_server_name in %s", path)
	}
	fi, err := os.Stat(path)
	if err != nil {
		return err
	}
	return os.WriteFile(path, []byte(out), fi.Mode().Perm())
}
