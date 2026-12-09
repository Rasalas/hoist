package tui

import (
	"context"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/rasalas/hoist/internal/deploy"
	"github.com/rasalas/hoist/internal/gitdiff"
	"github.com/rasalas/hoist/internal/remote"
	"github.com/rasalas/hoist/internal/ui/theme"
)

func keys(m *pushModel, ks ...string) {
	for _, k := range ks {
		var msg tea.KeyMsg
		switch k {
		case "enter":
			msg = tea.KeyMsg{Type: tea.KeyEnter}
		case "esc":
			msg = tea.KeyMsg{Type: tea.KeyEsc}
		case "tab":
			msg = tea.KeyMsg{Type: tea.KeyTab}
		case " ":
			msg = tea.KeyMsg{Type: tea.KeySpace, Runes: []rune(" ")}
		default:
			msg = tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(k)}
		}
		m.Update(msg)
	}
}

func testModel(live bool) *pushModel {
	never := func(context.Context, *Bridge) (remote.Client, string, error) { panic("must not connect") }
	in := PushInput{
		Theme:   theme.New(theme.Options{Plain: true}),
		Target:  TargetInfo{Live: live, EnvLabel: "LIVE", Host: "www.example.invalid", URL: "sftp://u@www.example.invalid:22/www"},
		Uploads: []deploy.Item{{Op: deploy.Upload, Kind: gitdiff.Modified, Rel: "a.php"}, {Op: deploy.Upload, Kind: gitdiff.Added, Rel: "b.php"}},
		Deletes: []deploy.Item{{Op: deploy.Delete, Kind: gitdiff.Deleted, Rel: "old.php"}},
		Connect: never,
	}
	m := newPushModel(in, &Bridge{})
	m.Update(tea.WindowSizeMsg{Width: 100, Height: 30})
	return m
}

func TestDeletesStayOffUntilArmed(t *testing.T) {
	m := testModel(true)
	if ups, dels := m.selection(); len(ups) != 2 || len(dels) != 0 {
		t.Fatalf("initial selection ups=%d dels=%d", len(ups), len(dels))
	}
	keys(m, "a", "a") // all/none twice: uploads back on, deletes untouched
	if _, dels := m.selection(); len(dels) != 0 {
		t.Fatal("'a' must never arm deletes")
	}
	keys(m, "d")
	if _, dels := m.selection(); len(dels) != 1 || !m.armed {
		t.Fatal("'d' should arm deletes")
	}
	keys(m, "d")
	if _, dels := m.selection(); len(dels) != 0 {
		t.Fatal("second 'd' should disarm")
	}
	keys(m, "g", " ")
	if ups, _ := m.selection(); len(ups) != 1 {
		t.Fatal("space should deselect the first upload")
	}
}

func TestLiveGateNeedsExactHost(t *testing.T) {
	m := testModel(true)
	keys(m, "enter")
	if m.phase != phaseGate {
		t.Fatalf("phase = %v", m.phase)
	}
	for _, r := range "www.example.inval" {
		keys(m, string(r))
	}
	keys(m, "enter")
	if m.phase != phaseGate {
		t.Fatal("partial host must not unlock the upload")
	}
	keys(m, "esc")
	if m.phase != phaseReview {
		t.Fatal("esc should go back to the review")
	}
	if v := m.View(); v == "" {
		t.Fatal("empty view")
	}
}

func TestStagingDockDefaultsToCancel(t *testing.T) {
	m := testModel(false)
	keys(m, "enter", "enter")
	if m.phase != phaseReview {
		t.Fatalf("enter twice must land on Cancel, phase = %v", m.phase)
	}
}
