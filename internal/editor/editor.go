// Package editor resolves and starts the user's text editor.
package editor

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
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
	args, err := Resolve(getenv)
	if err != nil {
		return nil, err
	}
	cmd := exec.Command(args[0], append(args[1:], file)...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	return cmd, nil
}

// Split splits s into words like a POSIX shell does, honouring single and
// double quotes and backslashes; it does not expand variables.
func Split(s string) ([]string, error) {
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
