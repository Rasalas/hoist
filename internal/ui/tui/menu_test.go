package tui

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
)

// demoMenu is the menu of hoist demo, with the rows it has.
func demoMenu() MenuInput {
	in := MenuInput{Command: "demo", Context: "sample project, simulated server; nothing reaches the network", Enter: "start", Leave: "leave"}
	for _, g := range []struct {
		name string
		rows [][3]string
	}{
		{"Deploy", [][3]string{
			{"Push a few changes", "hoist push", "up goes into the files, enter shows a diff, d arms the delete"},
			{"Push 270 files in folders", "hoist push", "up goes into the list, enter opens a folder, space leaves it out"},
			{"Remove ignored files from the server", "hoist clean --ignored", "docs/, docker/ and scripts/ went up before they were ignored"}}},
		{"Look and undo", [][3]string{
			{"See what is not deployed yet", "hoist status", "compares git with the commit on the server"},
			{"Undo the last push", "hoist rollback", "puts the files back from the backup the push made"},
			{"Look around on the server", "hoist browse", "g downloads, e edits a file, n creates a folder, q leaves"}}},
		{"Someone else changed the server", [][3]string{
			{"Keep a fix made on the server", "hoist push", "up to the footer, p merges the server's change, then upload"},
			{"Both changed the same line", "hoist pull", "the file gets conflict markers, as in git"},
			{"Clear up after an uncommitted upload", "hoist push", ""},
			{"Compare every file on the server", "hoist verify --extra", ""}}},
		{"Guard rails", [][3]string{
			{"Keep a database dump off the site", "hoist push", ""},
			{"Delete 84 files at once", "hoist push --delete", ""},
			{"Push while a colleague is deploying", "hoist push", ""}}},
		{"Releases over SSH", [][3]string{
			{"Deploy a Laravel release", "hoist push", "build, upload, migrate, then one switch to the new release"},
			{"A migration fails before the switch", "hoist push", ""},
			{"A task fails after the switch", "hoist push", ""}}},
		{"Setup", [][3]string{
			{"Find files anyone can download", "hoist doctor", ""},
			{"Connect a project to its server", "hoist init", "go down to acme-shop/, space chooses it"}}},
	} {
		for _, r := range g.rows {
			in.Rows = append(in.Rows, MenuRow{Group: g.name, Text: r[0], Command: r[1], About: r[2]})
		}
	}
	in.Rows = append(in.Rows, MenuRow{Gap: true, Text: "Open a shell in the sample project", About: "type the commands yourself; exit brings you back here"})
	return in
}

// demoNext is the menu after a push.
func demoNext() MenuInput {
	return MenuInput{Title: "What next?", Enter: "run", Leave: "back to the list", Rows: []MenuRow{
		{Text: "See what git and the server say now", Command: "hoist status"},
		{Text: "Undo it", Command: "hoist rollback", About: "puts the files back from the backup hoist made"},
		{Text: "Compare every file on the server", Command: "hoist verify"},
		{Text: "Look around on the server", Command: "hoist browse"},
		{Gap: true, Text: "Open a shell here", About: "in this project, as you left it; exit brings you back to this menu"},
		{Text: "Back to the list", About: "everything there is to try; this project is removed"},
		{Text: "Leave"}}}
}

func menu(in MenuInput, w, h int, keys ...string) *menuModel {
	if in.Theme.Renderer == nil {
		in.Theme = plainTheme
	}
	m := newMenu(in, w, h)
	m.Update(readyMsg{})
	press(m, keys...)
	return m
}

func (m *menuModel) at() string {
	n, _ := m.list.current()
	return m.in.Rows[n.Index].Text
}

func TestMenuChoosesARow(t *testing.T) {
	for _, c := range []struct {
		keys []string
		want int
	}{
		{[]string{"enter"}, 0},
		{[]string{"up", "enter"}, 0},
		{[]string{"down", "down", "down", "enter"}, 3}, // past a heading
		{[]string{"j", "j", "k", "enter"}, 1},
		{[]string{"G", "down", "enter"}, 18},
		{[]string{"G", "g", "enter"}, 0},
		{[]string{"esc"}, -1},
		{[]string{"down", "q"}, -1},
	} {
		m := menu(demoMenu(), 100, 30, c.keys...)
		if !m.done || m.cancel || m.picked != c.want {
			t.Errorf("%v: done %v, cancel %v, picked %d, want %d", c.keys, m.done, m.cancel, m.picked, c.want)
		}
		if v := m.View(); v != "" {
			t.Errorf("%v: the menu leaves %q", c.keys, v)
		}
	}
	if m := menu(demoMenu(), 100, 30, "ctrl+c"); !m.done || !m.cancel {
		t.Error("ctrl+c cancels")
	}
}

// A key pressed before the menu was there does not choose, except ctrl+c.
func TestMenuIgnoresEarlyKeys(t *testing.T) {
	in := demoMenu()
	in.Theme = plainTheme
	m := newMenu(in, 100, 30)
	press(m, "down", "enter", "esc")
	if m.done || m.at() != "Push a few changes" {
		t.Errorf("done %v at %q", m.done, m.at())
	}
	press(m, "ctrl+c")
	if !m.cancel {
		t.Error("ctrl+c cancels at once")
	}
}

func TestMenuStartsOnTheLastRow(t *testing.T) {
	in := demoMenu()
	in.Start = 12
	if m := menu(in, 80, 20); m.at() != "Push while a colleague is deploying" || !strings.Contains(m.View(), "> Push while") {
		t.Errorf("at %q:\n%s", m.at(), m.View())
	}
}

// In every size the frame fits, shows the cursor and keeps it over a resize.
func TestMenuFitsEveryTerminal(t *testing.T) {
	check := func(m *menuModel, w, h int) {
		t.Helper()
		v := m.View()
		lines := strings.Split(v, "\n")
		if len(lines) > max(h-1, 4) {
			t.Errorf("%dx%d: %d lines:\n%s", w, h, len(lines), v)
		}
		for _, l := range lines {
			if ansi.StringWidth(l) >= max(w, 13) {
				t.Errorf("%dx%d: too wide: %q", w, h, l)
			}
		}
		if h > 6 && !strings.Contains(v, "> ") {
			t.Errorf("%dx%d: no cursor:\n%s", w, h, v)
		}
	}
	for _, in := range []MenuInput{demoMenu(), demoNext()} {
		for _, w := range []int{20, 50, 60, 64, 80, 120} {
			for _, h := range []int{5, 10, 20, 24, 30, 50} {
				m := menu(in, w, h)
				check(m, w, h)
				for range in.Rows {
					press(m, "down")
					check(m, w, h)
				}
				at := m.at()
				m.Update(tea.WindowSizeMsg{Width: 70, Height: 12})
				check(m, 70, 12)
				if m.at() != at {
					t.Errorf("%dx%d: a resize moved the cursor from %q to %q", w, h, at, m.at())
				}
			}
		}
	}
}

// Blank lines go before rows scroll, and the heading shows with its first row.
func TestMenuGivesUpBlankLinesFirst(t *testing.T) {
	in := demoMenu()
	blank := func(h int) (n int, counted bool) {
		v := menu(in, 80, h).View()
		for _, l := range strings.Split(v, "\n") {
			if l == "" {
				n++
			}
		}
		return n, strings.Contains(v, " of 25 lines")
	}
	for _, c := range []struct {
		h, blanks int
		counted   bool
	}{{50, 8, false}, {37, 8, false}, {36, 2, false}, {31, 2, false}, {30, 1, false}, {29, 0, false}, {28, 0, true}} {
		if n, counted := blank(c.h); n != c.blanks || counted != c.counted {
			t.Errorf("height %d: %d blank lines, counted %v", c.h, n, counted)
		}
	}
	m := menu(in, 80, 12, "G")
	for m.at() != "Deploy a Laravel release" {
		press(m, "up")
	}
	if !strings.Contains(m.View(), "Releases over SSH") {
		t.Errorf("the heading of the first row is missing:\n%s", m.View())
	}
}

// Without room for the commands, the line below the list names it.
func TestMenuNarrowShowsTheCommandBelow(t *testing.T) {
	v := menu(demoMenu(), 50, 30, "down", "down").View()
	if strings.Count(v, "hoist clean --ignored") != 1 || !strings.Contains(v, "\n  hoist clean --ignored | docs/") {
		t.Errorf("narrow:\n%s", v)
	}
}

func TestMenuEndsWithTheTerminal(t *testing.T) {
	for name, end := range map[string]func(cancel context.CancelFunc) tea.ProgramOption{
		"hangup": func(cancel context.CancelFunc) tea.ProgramOption { cancel(); return tea.WithInput(nil) },
		"eof":    func(context.CancelFunc) tea.ProgramOption { return tea.WithInput(readerInput{strings.NewReader("")}) },
	} {
		ctx, cancel := context.WithCancel(context.Background())
		in := demoMenu()
		in.Theme = plainTheme
		var out bytes.Buffer
		_, err := runWith(ctx, newMenu(in, 80, 24), endMsg{}, end(cancel), tea.WithOutput(&out))
		cancel()
		if !errors.Is(err, ErrCancelled) {
			t.Errorf("%s: %v", name, fmt.Sprint(err))
		}
	}
}
