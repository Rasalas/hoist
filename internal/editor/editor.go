// Package editor resolves and starts the user's text editor.
package editor

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
)

// lookPath is swapped in tests.
var (
	defaultLookPath = exec.LookPath
	lookPath        = defaultLookPath
)

// Resolve returns the editor command line: $VISUAL, $EDITOR, "code --wait"
// when VS Code is on PATH, else vi. getenv reads the environment.
func Resolve(getenv func(string) string) ([]string, error) {
	for _, env := range []string{"VISUAL", "EDITOR"} {
		if v := strings.TrimSpace(getenv(env)); v != "" {
			args, err := Split(v)
			if err != nil {
				return nil, fmt.Errorf("$%s: %w", env, err)
			}
			if len(args) > 0 {
				return args, nil
			}
		}
	}
	if _, err := lookPath("code"); err == nil {
		return []string{"code", "--wait"}, nil
	}
	return []string{"vi"}, nil
}

// Command returns the editor command for file, wired to the terminal.
func Command(file string, getenv func(string) string) (*exec.Cmd, error) {
	return commandFor(runtime.GOOS, file, getenv)
}

func commandFor(goos, file string, getenv func(string) string) (*exec.Cmd, error) {
	args, err := Resolve(getenv)
	if err != nil {
		return nil, err
	}
	cmd := exec.Command(args[0], append(args[1:], file)...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	if goos == "windows" {
		// A working folder cannot be deleted on Windows, and a GUI editor may
		// outlive hoist: start it next to the file, not in the project.
		cmd.Dir = filepath.Dir(file)
	}
	return cmd, nil
}

// Split splits an editor command line with the rules of this OS.
func Split(s string) ([]string, error) { return splitFor(runtime.GOOS, s, isFile) }

func isFile(p string) bool {
	fi, err := os.Stat(p)
	return err == nil && fi.Mode().IsRegular()
}

func splitFor(goos, s string, exists func(string) bool) ([]string, error) {
	if goos == "windows" {
		return splitWindows(s, exists)
	}
	return splitPOSIX(s)
}

// splitWindows keeps backslashes and groups words in double quotes. An
// unquoted program path with spaces is found the way CreateProcess finds it:
// the shortest run of leading words that names an existing file.
func splitWindows(s string, exists func(string) bool) ([]string, error) {
	var (
		words  []string
		quoted []bool
		cur    strings.Builder
		word   bool
		inq    bool
		hadq   bool
	)
	for _, r := range s {
		switch {
		case r == '"':
			inq, word, hadq = !inq, true, true
		case !inq && (r == ' ' || r == '\t' || r == '\n'):
			if word {
				words, quoted = append(words, cur.String()), append(quoted, hadq)
				cur.Reset()
				word, hadq = false, false
			}
		default:
			cur.WriteRune(r)
			word = true
		}
	}
	if inq {
		return nil, errors.New("unterminated quote")
	}
	if word {
		words, quoted = append(words, cur.String()), append(quoted, hadq)
	}
	if len(words) < 2 || quoted[0] || exists(words[0]) || exists(words[0]+".exe") {
		return words, nil
	}
	for n := 2; n <= len(words); n++ {
		if quoted[n-1] {
			break
		}
		prog := strings.Join(words[:n], " ")
		if exists(prog) || exists(prog+".exe") {
			return append([]string{prog}, words[n:]...), nil
		}
	}
	return words, nil
}

// splitPOSIX splits s into words like a POSIX shell does, honouring single
// and double quotes and backslashes; it does not expand variables.
func splitPOSIX(s string) ([]string, error) {
	var (
		words []string
		cur   strings.Builder
		word  bool
		quote rune
	)
	rs := []rune(s)
	for i := 0; i < len(rs); i++ {
		r := rs[i]
		switch {
		case quote == '\'':
			if r == '\'' {
				quote = 0
			} else {
				cur.WriteRune(r)
			}
		case quote == '"':
			switch {
			case r == '"':
				quote = 0
			case r == '\\' && i+1 < len(rs) && strings.ContainsRune(`"\$`+"`", rs[i+1]):
				i++
				cur.WriteRune(rs[i])
			default:
				cur.WriteRune(r)
			}
		case r == '\'' || r == '"':
			quote, word = r, true
		case r == '\\':
			if i+1 < len(rs) {
				i++
				cur.WriteRune(rs[i])
				word = true
			}
		case r == ' ' || r == '\t' || r == '\n':
			if word {
				words = append(words, cur.String())
				cur.Reset()
				word = false
			}
		default:
			cur.WriteRune(r)
			word = true
		}
	}
	if quote != 0 {
		return nil, errors.New("unterminated quote")
	}
	if word {
		words = append(words, cur.String())
	}
	return words, nil
}
