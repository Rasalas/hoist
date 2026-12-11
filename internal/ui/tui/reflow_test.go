package tui

import (
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
)

type staticModel string

func (s staticModel) Init() tea.Cmd                       { return nil }
func (s staticModel) Update(tea.Msg) (tea.Model, tea.Cmd) { return s, nil }
func (s staticModel) View() string                        { return string(s) }

// Only a narrower terminal clears the screen, once, before the next frame.
func TestReflowClearsOnceAfterNarrowing(t *testing.T) {
	f, err := os.Create(filepath.Join(t.TempDir(), "out"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	narrowed := new(atomic.Bool)
	out := reflowOutput{f, narrowed}
	var m tea.Model = reflowModel{Model: staticModel("› site.css\n  Upload  Cancel"), narrowed: narrowed}
	frame := func(msg tea.Msg) {
		if msg != nil {
			m, _ = m.Update(msg)
		}
		if _, err := out.Write([]byte(ansi.CursorUp(1) + m.View())); err != nil {
			t.Fatal(err)
		}
	}
	frame(tea.WindowSizeMsg{Width: 100, Height: 30})
	frame(tea.WindowSizeMsg{Width: 120, Height: 30})
	frame(tea.WindowSizeMsg{Width: 60, Height: 30})
	frame(nil)
	frame(tea.WindowSizeMsg{Width: 60, Height: 20})

	got, err := os.ReadFile(f.Name())
	if err != nil {
		t.Fatal(err)
	}
	up, v := ansi.CursorUp(1), "› site.css\n  Upload  Cancel"
	if want := up + v + up + v + reflowClear + up + v + up + v + up + v; string(got) != want {
		t.Errorf("output\n%q\nwant\n%q", got, want)
	}
}

// Bubble Tea truncates lines to the width; the mark must survive that.
func TestReflowMarkSurvivesTruncation(t *testing.T) {
	if got := ansi.Truncate(reflowMark+"Upload 7 files", 6, ""); got != reflowMark+"Upload" {
		t.Errorf("Truncate = %q", got)
	}
}
