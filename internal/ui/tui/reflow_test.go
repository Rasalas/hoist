package tui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
)

type staticModel string

func (s staticModel) Init() tea.Cmd                       { return nil }
func (s staticModel) Update(tea.Msg) (tea.Model, tea.Cmd) { return s, nil }
func (s staticModel) View() string                        { return string(s) }

// reflowRun draws frames of view at the given sizes as Bubble Tea would and
// returns what each wrote.
func reflowRun(t *testing.T, view string, sizes ...tea.WindowSizeMsg) []string {
	t.Helper()
	f, err := os.Create(filepath.Join(t.TempDir(), "out"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	r := new(reflow)
	out := reflowOutput{f, r}
	var m tea.Model = reflowModel{Model: staticModel(view), r: r}
	var got []string
	end := 0
	for _, size := range sizes {
		m, _ = m.Update(size)
		if _, err := out.Write([]byte(ansi.CursorUp(strings.Count(view, "\n")) + m.View())); err != nil {
			t.Fatal(err)
		}
		b, err := os.ReadFile(f.Name())
		if err != nil {
			t.Fatal(err)
		}
		got = append(got, string(b[end:]))
		end = len(b)
	}
	return got
}

func erase(rows int) string {
	return strings.Repeat(ansi.EraseEntireLine+ansi.CursorUp(1), rows) + ansi.EraseEntireLine
}

// Only a narrower terminal clears the screen, once, before the next frame,
// and after wiping the old one so that it does not land in the scrollback.
func TestReflowClearsOnceAfterNarrowing(t *testing.T) {
	v := "› site.css\n  Upload  Cancel"
	got := reflowRun(t, v, tea.WindowSizeMsg{Width: 100, Height: 30}, tea.WindowSizeMsg{Width: 120, Height: 30},
		tea.WindowSizeMsg{Width: 60, Height: 30}, tea.WindowSizeMsg{Width: 60, Height: 30}, tea.WindowSizeMsg{Width: 8, Height: 30})
	frame := ansi.CursorUp(1) + v
	cleared := func(rows int) string {
		return ansi.EraseScreenBelow + erase(rows) + reflowClear + strings.Repeat("\n", reflowGap) + v
	}
	for i, want := range []string{frame, frame, cleared(1), frame, cleared(2)} { // "› site.css" wraps at 8 cells
		if got[i] != want {
			t.Errorf("frame %d\n%q\nwant\n%q", i, got[i], want)
		}
	}
}

// Rows a shorter terminal pushed into the scrollback are wiped when a taller
// one brings them back.
func TestReflowWipesRowsThatComeBack(t *testing.T) {
	v := "1\n2\n3\n4\n5\n6"
	got := reflowRun(t, v, tea.WindowSizeMsg{Width: 80, Height: 24}, tea.WindowSizeMsg{Width: 80, Height: 4},
		tea.WindowSizeMsg{Width: 80, Height: 5}, tea.WindowSizeMsg{Width: 80, Height: 24}, tea.WindowSizeMsg{Width: 80, Height: 30})
	frame := ansi.CursorUp(5) + v
	// Four rows fit, two went up; one comes back, then the other.
	for i, want := range []string{frame, frame, erase(3+1) + v, erase(4+1) + v, frame} {
		if got[i] != want {
			t.Errorf("frame %d\n%q\nwant\n%q", i, got[i], want)
		}
	}
}

func TestReflowErasesWholeRows(t *testing.T) {
	in := ansi.CursorUp(2) + "a" + ansi.EraseLineRight + "\r\n\nfull\r\nb" + ansi.EraseLineRight + "\r"
	want := ansi.CursorUp(2) + ansi.EraseEntireLine + "a" + ansi.EraseLineRight + "\r\n\nfull\r\n" + ansi.EraseEntireLine + "b" + ansi.EraseLineRight + "\r"
	if got := string(wholeRows([]byte(in))); got != want {
		t.Errorf("got\n%q\nwant\n%q", got, want)
	}
}

// Bubble Tea truncates lines to the width; the mark must survive that.
func TestReflowMarkSurvivesTruncation(t *testing.T) {
	if got := ansi.Truncate(reflowMark+"Upload 7 files", 6, ""); got != reflowMark+"Upload" {
		t.Errorf("Truncate = %q", got)
	}
}
