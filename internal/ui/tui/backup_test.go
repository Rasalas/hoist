package tui

import (
	"errors"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/rasalas/hoist/internal/remote/remotetest"
	"github.com/rasalas/hoist/internal/ui/theme"
)

func TestBackupScreenShowsProgressAndErrors(t *testing.T) {
	m := &backupModel{in: BackupInput{Theme: theme.New(theme.Options{Plain: true}), Target: TargetInfo{Host: "h.example.invalid", EnvLabel: "STAGING"}},
		ch: chrome{th: theme.New(theme.Options{Plain: true})}, help: theme.NewHelp(theme.New(theme.Options{Plain: true})), bar: theme.NewProgress(theme.New(theme.Options{Plain: true}), 40)}
	m.Update(tea.WindowSizeMsg{Width: 100, Height: 30})
	m.client = remotetest.NewMem(nil)
	m.cancel = func() {}
	m.start = time.Now()
	m.Update(backupStatusMsg{Files: 3, Done: 1, Bytes: 10, TotalBytes: 30, Current: "a.php", Workers: 2})
	m.Update(backupStatusMsg{Files: 3, Done: 2, Fail: 1, Bytes: 10, TotalBytes: 30, Current: "b.php", Err: errors.New("permission denied"), Workers: 2})
	v := m.View()
	for _, want := range []string{"Copying 2 of 3 files", "a.php", "b.php  permission denied", "copying", "2 connections"} {
		if !strings.Contains(v, want) {
			t.Errorf("view lacks %q:\n%s", want, v)
		}
	}
	m.Update(tea.KeyMsg{Type: tea.KeyCtrlC})
	if !m.stopping || m.aborted {
		t.Error("first ctrl+c stops the run, it does not quit")
	}
	m.Update(backupDoneMsg{ID: "x", Where: ".hoist/snapshots/x", Errors: []string{"b.php: permission denied"}, Files: 1})
	v = m.View()
	if !strings.Contains(v, "SNAPSHOT INCOMPLETE") || !strings.Contains(v, "b.php: permission denied") {
		t.Errorf("done view:\n%s", v)
	}
}
