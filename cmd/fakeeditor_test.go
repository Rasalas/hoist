package cmd

import (
	"fmt"
	"os"
	"runtime"
	"strings"
	"testing"
)

// fakeEditorArg makes the test binary act as $VISUAL: no shell script, so
// the edit tests run on Windows too.
const fakeEditorArg = "-hoist-fake-editor"

func init() {
	if len(os.Args) > 2 && os.Args[1] == fakeEditorArg {
		os.Exit(fakeEditor(os.Args[2], os.Args[3:]))
	}
}

// fakeEdit is what the fake editor does with the file: an op and its arguments.
type fakeEdit []string

func appendLine(s string) fakeEdit { return fakeEdit{"append", s} }

// overwriteAndFail writes s and exits with 1, like an editor that crashed.
func overwriteAndFail(s string) fakeEdit { return fakeEdit{"fail", s} }

func replaceIn(old, new string) fakeEdit { return fakeEdit{"replace", old, new} }

var leaveAlone = fakeEdit{"none"}

func fakeEditor(op string, args []string) int {
	file := args[len(args)-1]
	args = args[:len(args)-1]
	data, err := os.ReadFile(file)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	code := 0
	switch op {
	case "none":
		return 0
	case "append":
		data = append(data, args[0]+"\n"...)
	case "fail":
		data, code = []byte(args[0]+"\n"), 1
	case "replace":
		data = []byte(strings.Replace(string(data), args[0], args[1], 1))
	default:
		fmt.Fprintln(os.Stderr, "fake editor: unknown op", op)
		return 2
	}
	if err := os.WriteFile(file, data, 0o600); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	return code
}

// visual is the $VISUAL value that runs e through this test binary.
func (e fakeEdit) visual(t *testing.T) string {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	words := append([]string{exe, fakeEditorArg}, e...)
	for i, w := range words {
		words[i] = editorQuote(w)
	}
	return strings.Join(words, " ")
}

func editorQuote(s string) string {
	if runtime.GOOS == "windows" {
		return `"` + s + `"`
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}
