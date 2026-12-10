package editor

import (
	"errors"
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
		got, err := Split(in)
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("Split(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	if _, err := Split(`vim "open`); err == nil {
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
