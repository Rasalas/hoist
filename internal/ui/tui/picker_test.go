package tui

import (
	"context"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/rasalas/hoist/internal/remote"
	"github.com/rasalas/hoist/internal/remote/remotetest"
)

// drive runs commands returned by the model synchronously, like the program loop.
func drive(m tea.Model, cmd tea.Cmd) {
	for cmd != nil {
		msg := cmd()
		if msg == nil {
			return
		}
		if _, ok := msg.(tea.QuitMsg); ok {
			return
		}
		if b, ok := msg.(tea.BatchMsg); ok {
			for _, c := range b {
				drive(m, c)
			}
			return
		}
		_, cmd = m.Update(msg)
	}
}

func press(m tea.Model, keys ...string) {
	for _, k := range keys {
		_, cmd := m.Update(key(k))
		drive(m, cmd)
	}
}

func TestPickerNavigatesAndPicksAFolder(t *testing.T) {
	mem := remotetest.NewMem(map[string]string{"/www/site/index.php": "x", "/www/site/css/a.css": "y", "/logs/a.log": "z"})
	m := newPicker(PickerInput{Theme: plainTheme, Mode: PickDir, Start: "/", List: memList(mem)}, 80, 30)
	drive(m, m.Init())
	if !strings.Contains(m.View(), "www/") || strings.Contains(m.View(), "a.log") {
		t.Fatalf("root listing (folders only):\n%s", m.View())
	}
	press(m, "down", "down", "enter") // ./ , logs/, www/
	if m.dir != "/www" {
		t.Fatalf("dir %q\n%s", m.dir, m.View())
	}
	press(m, "backspace")
	if m.dir != "/" || m.cursor != 2 {
		t.Errorf("backspace goes up and keeps the cursor on www/: %q %d", m.dir, m.cursor)
	}
	press(m, "enter", "/", "si", "enter", "space")
	if !m.done || m.picked != "/www/site" {
		t.Errorf("picked %q done=%v\n%s", m.picked, m.done, m.View())
	}
}

func TestPickerPicksAFile(t *testing.T) {
	mem := remotetest.NewMem(map[string]string{"/www/index.php": "x", "/www/.htaccess": "y"})
	m := newPicker(PickerInput{Theme: plainTheme, Mode: PickFile, Start: "/www", List: memList(mem)}, 80, 30)
	drive(m, m.Init())
	press(m, "down", "enter")
	if m.picked != "/www/index.php" {
		t.Errorf("picked %q\n%s", m.picked, m.View())
	}
	m = newPicker(PickerInput{Theme: plainTheme, Mode: PickFile, Start: "/www", List: memList(mem)}, 80, 30)
	drive(m, m.Init())
	press(m, "esc")
	if !m.cancel {
		t.Error("esc cancels")
	}
}

func TestPickerCreatesAFolderAfterConfirmation(t *testing.T) {
	mem := remotetest.NewMem(map[string]string{"/www/index.php": "x"})
	var created []string
	m := newPicker(PickerInput{Theme: plainTheme, Mode: PickDir, Start: "/www", Target: "prod", Live: true, List: memList(mem),
		Mkdir: func(d string) (string, error) {
			created = append(created, d)
			return "created " + d, mem.MkdirAll(context.Background(), d)
		}}, 80, 30)
	drive(m, m.Init())
	press(m, "n", "a/b")
	press(m, "enter")
	if len(created) > 0 || !strings.Contains(m.View(), "slash") {
		t.Fatalf("a name with a slash must be refused:\n%s", m.View())
	}
	press(m, "n", "new", "enter")
	if !strings.Contains(m.View(), "Create /www/new on prod?") || len(created) > 0 {
		t.Fatalf("n must ask before creating:\n%s", m.View())
	}
	press(m, "enter")
	if len(created) != 1 || created[0] != "/www/new" {
		t.Fatalf("created %v", created)
	}
	if !strings.Contains(m.View(), "new/") || !strings.Contains(m.View(), "created /www/new") {
		t.Errorf("the new folder should be listed with a note:\n%s", m.View())
	}
}

func TestPickerFallsBackToTheRootWhenTheStartIsMissing(t *testing.T) {
	mem := remotetest.NewMem(map[string]string{"/www/index.php": "x"})
	m := newPicker(PickerInput{Theme: plainTheme, Mode: PickDir, Start: "/nope", List: memList(mem)}, 80, 30)
	drive(m, m.Init())
	if m.dir != "/" {
		t.Errorf("dir %q", m.dir)
	}
}

func memList(m *remotetest.Mem) func(string) ([]remote.Entry, error) {
	return func(dir string) ([]remote.Entry, error) { return m.List(context.Background(), dir) }
}
