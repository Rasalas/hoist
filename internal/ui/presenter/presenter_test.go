package presenter

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/rasalas/hoist/internal/app"
	"github.com/rasalas/hoist/internal/config"
)

func runtimeFor(stdout, stderr *bytes.Buffer) *app.Runtime {
	return &app.Runtime{Stdout: stdout, Stderr: stderr, LookupEnv: func(string) (string, bool) { return "", false }}
}

func TestJSONKeepsTheDocumentAloneOnStdout(t *testing.T) {
	t.Parallel()
	var out, errb bytes.Buffer
	o, ix := New(runtimeFor(&out, &errb), Options{JSON: true})
	if _, ok := ix.(app.Nobody); !ok {
		t.Errorf("--json asks %T", ix)
	}
	o.Emit(app.Header{Command: "push"})
	o.Emit(app.Warn{Text: "careful"})
	o.Emit(app.Line{Text: "a line"})
	o.Emit(app.Remark{Text: "for people"})
	o.Emit(app.Report{Doc: &app.RunReport{PlanReport: app.PlanReport{Command: "push", Target: &config.Target{Name: "web"}}, Result: "nothing"}})
	var doc map[string]any
	if err := json.Unmarshal(out.Bytes(), &doc); err != nil {
		t.Fatalf("stdout is not one document: %v\n%s", err, out.String())
	}
	for _, k := range []string{"uploads", "deletes", "skipped", "includes", "drift", "identical", "files", "leftovers", "cleaned", "warnings"} {
		if v, ok := doc[k].([]any); !ok || len(v) != 0 {
			t.Errorf("%s = %#v, want []", k, doc[k])
		}
	}
	if doc["schema"] != float64(1) || doc["command"] != "push" || doc["result"] != "nothing" {
		t.Errorf("doc %v", doc)
	}
	if e := errb.String(); !strings.Contains(e, "warning: careful") || !strings.Contains(e, "a line") || strings.Contains(e, "for people") {
		t.Errorf("stderr %q", e)
	}
}

func TestPlainCollectsWarningsForTheTargetCard(t *testing.T) {
	t.Parallel()
	var out, errb bytes.Buffer
	o, _ := New(runtimeFor(&out, &errb), Options{})
	o.Emit(app.Warn{Text: "server sent no MLSD"})
	o.Emit(app.TargetCard{Target: app.Target{Name: "web", Env: "LIVE", Live: true}, Status: []app.Note{{Tone: app.ToneOK, Text: []string{"signed in"}}}})
	if errb.Len() != 0 || !strings.Contains(out.String(), "server sent no MLSD") || !strings.Contains(out.String(), "signed in") {
		t.Errorf("stdout %q stderr %q", out.String(), errb.String())
	}
	out.Reset()
	o.Emit(app.Warn{Text: "now", Now: true})
	if !strings.Contains(errb.String(), "warning: now") || out.Len() != 0 {
		t.Errorf("stdout %q stderr %q", out.String(), errb.String())
	}
}

func TestPlainCountedProgressIsThrottledOnStderr(t *testing.T) {
	t.Parallel()
	var out, errb bytes.Buffer
	now := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	rt := runtimeFor(&out, &errb)
	rt.Now = func() time.Time { return now }
	o, _ := New(rt, Options{})
	step := func(done int, after time.Duration) {
		now = now.Add(after)
		o.Emit(app.Busy{Text: "Comparing with the server", Done: done, Total: 100})
	}
	step(0, 0)
	step(5, time.Second) // still quiet
	if errb.Len() != 0 {
		t.Fatalf("a short run printed %q", errb.String())
	}
	step(6, 2*time.Second)   // first line
	step(7, time.Second)     // same tenth
	step(12, time.Second)    // next tenth
	step(13, 11*time.Second) // a while without a new tenth
	want := "Comparing with the server  6 of 100\nComparing with the server  12 of 100\nComparing with the server  13 of 100\n"
	if errb.String() != want || out.Len() != 0 {
		t.Errorf("stderr %q, stdout %q", errb.String(), out.String())
	}
	errb.Reset()
	o.Emit(app.Idle{})
	o.Emit(app.Busy{Text: "Comparing with the server", Done: 50, Total: 100})
	o.Emit(app.Busy{Text: "Connecting"})
	if errb.Len() != 0 {
		t.Errorf("a new run or an uncounted line printed %q", errb.String())
	}
}

// The inline review draws the plan it asks about; everyone else prints it.
func TestPlanCardIsLeftToTheInlineReview(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name          string
		stdin, stdout bool
		o             Options
		asks, printed bool
	}{
		{"inline", true, true, Options{}, true, false},
		{"inline, not asking", true, true, Options{}, false, true},
		{"input from a pipe", false, true, Options{}, true, true},
		{"output to a pipe", true, false, Options{}, true, true},
		{"--plain", true, true, Options{Plain: true}, true, true},
	} {
		var out, errb bytes.Buffer
		rt := runtimeFor(&out, &errb)
		rt.StdinTTY, rt.StdoutTTY = c.stdin, c.stdout
		o, _ := New(rt, c.o)
		o.Emit(app.PlanCard{Asks: c.asks, Plan: app.Plan{Title: "Plan", Files: []app.File{{Path: "index.php"}}}})
		if got := strings.Contains(out.String(), "index.php"); got != c.printed {
			t.Errorf("%s: printed %v, want %v", c.name, got, c.printed)
		}
	}
}
