package editor

import (
	"errors"
	"path/filepath"
	"reflect"
	"testing"
)

func TestSplit(t *testing.T) {
	for in, want := range map[string][]string{
		"vim":                                 {"vim"},
		"code --wait":                         {"code", "--wait"},
		`  subl  -w  `:                        {"subl", "-w"},
		`"/Applications/My Editor/bin/ed" -n`: {"/Applications/My Editor/bin/ed", "-n"},
		`emacs -nw --eval '(setq x "y")'`:     {"emacs", "-nw", "--eval", `(setq x "y")`},
		`my\ editor "a\"b" ''`:                {"my editor", `a"b`, ""},
	} {
		got, err := splitFor("linux", in, nothingExists)
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("Split(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	if _, err := splitFor("darwin", `vim "open`, nothingExists); err == nil {
		t.Error("unterminated quote should fail")
	}
}

func nothingExists(string) bool { return false }

func TestSplitWindows(t *testing.T) {
	exists := func(p string) bool {
		return p == `C:\Program Files\Editor\ed.exe` || p == `C:\Program Files\Code Editor\code.exe`
	}
	for in, want := range map[string][]string{
		`notepad`:            {"notepad"},
		`code --wait`:        {"code", "--wait"},
		`C:\Tools\ed.exe -n`: {`C:\Tools\ed.exe`, "-n"},
		`"C:\Program Files\Editor\ed.exe" --wait`:   {`C:\Program Files\Editor\ed.exe`, "--wait"},
		`C:\Program Files\Editor\ed.exe --wait`:     {`C:\Program Files\Editor\ed.exe`, "--wait"},
		`C:\Program Files\Editor\ed --wait`:         {`C:\Program Files\Editor\ed`, "--wait"},
		`C:\Program Files\Code Editor\code.exe -w`:  {`C:\Program Files\Code Editor\code.exe`, "-w"},
		`C:\Program Files\Missing\x.exe --wait`:     {`C:\Program`, `Files\Missing\x.exe`, "--wait"},
		`ed "C:\My Files\" 'x y'`:                   {"ed", `C:\My Files\`, "'x", "y'"},
		`"C:\Program Files\Editor\ed.exe" "a b" ""`: {`C:\Program Files\Editor\ed.exe`, "a b", ""},
	} {
		got, err := splitFor("windows", in, exists)
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("Windows: %q = %q, %v; want %q", in, got, err, want)
		}
	}
	if _, err := splitFor("windows", `"C:\Program Files\ed.exe --wait`, exists); err == nil {
		t.Error("unterminated quote should fail")
	}
}

func TestResolveOrder(t *testing.T) {
	onPath := true
	lookPath = func(string) (string, error) {
		if onPath {
			return "/usr/local/bin/code", nil
		}
		return "", errors.New("not found")
	}
	t.Cleanup(func() { lookPath = defaultLookPath })

	cases := []struct {
		visual, editor string
		code           bool
		want           []string
	}{
		{"nano -w", "vim", true, []string{"nano", "-w"}},
		{"", "vim", true, []string{"vim"}},
		{"", "", true, []string{"code", "--wait"}},
		{"", "", false, []string{"vi"}},
	}
	for _, c := range cases {
		env := map[string]string{"VISUAL": c.visual, "EDITOR": c.editor}
		onPath = c.code
		got, err := Resolve(func(k string) string { return env[k] })
		if err != nil || !reflect.DeepEqual(got, c.want) {
			t.Errorf("%+v: Resolve() = %q, %v", c, got, err)
		}
	}
}

func TestCommandStartsNextToTheFileOnWindows(t *testing.T) {
	getenv := func(k string) string {
		if k == "VISUAL" {
			return "notepad"
		}
		return ""
	}
	file := filepath.Join(t.TempDir(), "hoist-edit-1", ".htaccess")
	for goos, want := range map[string]string{"windows": filepath.Dir(file), "linux": "", "darwin": ""} {
		cmd, err := commandFor(goos, file, getenv)
		if err != nil || cmd.Dir != want || cmd.Args[len(cmd.Args)-1] != file {
			t.Errorf("%s: dir %q, args %q, %v", goos, cmd.Dir, cmd.Args, err)
		}
	}
}
