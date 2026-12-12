// Package presenter renders the events and results of internal/app for one
// audience: inline on a terminal, plain lines, --json or --porcelain. It
// also asks the person, when there is one, through an app.Interactor.
package presenter

import (
	"io"

	"github.com/rasalas/hoist/internal/app"
	"github.com/rasalas/hoist/internal/ui/theme"
	"github.com/rasalas/hoist/internal/ui/view"
)

// Options select the audience of a run.
type Options struct {
	Plain     bool // --plain
	JSON      bool // --json: the document on stdout, everything else on stderr
	Porcelain bool // --porcelain (hoist status)
}

// Audience is what a run's terminal allows.
type Audience struct {
	Styled      bool // stdout is a terminal, --plain is off and TERM is not dumb
	Interactive bool // styled and stdin is a terminal: TUIs and prompts
	StdinTTY    bool
}

// AudienceOf derives the audience from the runtime and flags.
func AudienceOf(rt *app.Runtime, o Options) Audience {
	a := Audience{StdinTTY: rt.StdinTTY}
	a.Styled = rt.StdoutTTY && !o.Plain && rt.Getenv("TERM") != "dumb"
	a.Interactive = a.Styled && a.StdinTTY
	if o.JSON {
		a.Interactive, a.StdinTTY = false, false
	}
	return a
}

// New returns the Output and Interactor of one run.
func New(rt *app.Runtime, o Options) (app.Output, app.Interactor) {
	au := AudienceOf(rt, o)
	th := theme.New(theme.Options{Plain: !au.Styled, Output: rt.Stdout, LookupEnv: rt.Env()})
	width, height := 0, func() int { return 0 }
	if rt.Size != nil {
		if rt.StdoutTTY {
			width, _ = rt.Size()
		}
		height = func() int { _, h := rt.Size(); return h }
	}
	q := quiet{th: th, out: rt.Stdout, errw: rt.Stderr}
	switch {
	case o.JSON:
		q.out = rt.Stderr
		return &jsonOut{quiet: q, doc: rt.Stdout}, app.Nobody{}
	case o.Porcelain:
		return &porcelain{quiet: q}, interactorFor(au, th, nil, rt)
	}
	h := &human{th: th, out: rt.Stdout, errw: rt.Stderr, width: width, height: height, anim: au.Interactive, now: rt.Now}
	h.copy.last = h.clock()
	return h, interactorFor(au, th, h, rt)
}

// quiet is the base of the presenters without cards: warnings and failures
// go to stderr, lines to out.
type quiet struct {
	th   theme.Theme
	out  io.Writer // stdout, or stderr with --json
	errw io.Writer
}

// emit handles the events every audience shows; it reports whether it did.
func (q quiet) emit(e app.Event) bool {
	switch e := e.(type) {
	case app.Warn:
		warnLine(q.th, q.errw, e.Text)
	case app.Info:
		if e.Now {
			io.WriteString(q.out, q.th.Styles.Muted.Render(e.Text)+"\n")
		}
	case app.Pass:
		passLine(q.th, q.out, e.Text)
	case app.Fail:
		failLines(q.th, q.errw, e)
	case app.Line:
		line(q.th, q.out, e)
	default:
		return false
	}
	return true
}

func warnLine(th theme.Theme, w io.Writer, msg string) {
	io.WriteString(w, th.Styles.Warn.Render("warning:")+" "+msg+"\n")
}

func passLine(th theme.Theme, w io.Writer, msg string) {
	io.WriteString(w, th.Styles.OK.Render(th.Glyphs.OK)+" "+msg+"\n")
}

func failLines(th theme.Theme, w io.Writer, f app.Fail) {
	if f.Text != "" {
		io.WriteString(w, th.Styles.Fail.Render(th.Glyphs.Fail)+" "+f.Text+"\n")
	}
	for _, l := range f.Lines {
		io.WriteString(w, l+"\n")
	}
}

func line(th theme.Theme, w io.Writer, l app.Line) {
	t := l.Text
	if l.Muted {
		t = th.Styles.Muted.Render(t)
	}
	io.WriteString(w, t+"\n")
}

// sep joins segments with the theme's separator.
func sep(th theme.Theme, segs []string) string {
	s := ""
	for i, p := range segs {
		if i > 0 {
			s += " " + th.Glyphs.Sep + " "
		}
		s += p
	}
	return s
}

// part converts a note to a view part.
func part(th theme.Theme, n app.Note) view.Part {
	text := sep(th, n.Text)
	switch n.Tone {
	case app.ToneText:
		return view.Text(text)
	case app.ToneOK:
		return view.OK(th, text)
	case app.ToneWarn:
		return view.Warn(th, text)
	case app.ToneBad:
		return view.Bad(th, text)
	case app.ToneInfo:
		return view.Note(th, text)
	}
	return view.Muted(text)
}

func parts(th theme.Theme, ns []app.Note) []view.Part {
	var out []view.Part
	for _, n := range ns {
		out = append(out, part(th, n))
	}
	return out
}

func viewFile(f app.File) view.File {
	return view.File{Path: f.Path, OldPath: f.OldPath, Sym: view.Sym(f.Change), Add: f.Add, Del: f.Del, Lines: f.Lines,
		Size: f.Size, Include: f.Include, Drift: f.Drift, Off: f.Off, CaseOf: f.CaseOf, Risky: f.Risky, Overlay: f.Overlay, Gone: f.Gone, Pulled: f.Pulled, Kept: f.Kept,
		LineEndings: f.LineEndings, Conflict: f.Conflict}
}

func viewFiles(fs []app.File) []view.File {
	var out []view.File
	for _, f := range fs {
		out = append(out, viewFile(f))
	}
	return out
}

// viewPlan converts a plan card for a terminal width wide.
func viewPlan(th theme.Theme, p app.Plan, width int) view.Plan {
	v := view.Plan{Title: p.Title, Meta: append([]string(nil), p.Meta...), Files: viewFiles(p.Files), Deletes: viewFiles(p.Deletes),
		DeleteNote: p.DeleteNote, Notes: parts(th, p.Notes), Empty: p.Empty, Flat: p.Flat}
	if p.Summary {
		v.Meta = append(v.Meta, view.Summary(th, v.Files))
	}
	if p.Diff != "" {
		v.Body = view.DiffLines(th, p.Diff, max(0, width-2), 200)
	}
	v.Steps = releaseSteps(p.Release)
	return v
}

// releaseSteps lists the shared paths and the tasks of a release plan.
func releaseSteps(r *app.ReleaseInfo) []view.Step {
	if r == nil {
		return nil
	}
	var steps []view.Step
	add := func(label string, rows []app.TaskRow) {
		if len(rows) == 0 {
			return
		}
		s := view.Step{Label: label}
		for _, t := range rows {
			s.Items = append(s.Items, view.StepItem{Name: t.Name, Destructive: t.Destructive})
		}
		steps = append(steps, s)
	}
	var shared []app.TaskRow
	for _, p := range r.Shared {
		shared = append(shared, app.TaskRow{Name: p})
	}
	add("Shared", shared)
	add("Build", r.Build)
	add("Before", r.Before)
	label := "After"
	if r.Rollback {
		label = "After rollback"
	}
	add(label, r.After)
	return steps
}

// Failure prints the error that ended a run on stderr, with lines of explanation.
func Failure(rt *app.Runtime, o Options, msg string, lines ...string) {
	au := AudienceOf(rt, o)
	th := theme.New(theme.Options{Plain: !au.Styled, Output: rt.Stdout, LookupEnv: rt.Env()})
	failLines(th, rt.Stderr, app.Fail{Text: msg, Lines: lines})
}

// UpdateNotice prints the daily update notice on stderr, after a blank line.
func UpdateNotice(rt *app.Runtime, o Options, msg string) {
	au := AudienceOf(rt, o)
	th := theme.New(theme.Options{Plain: !au.Styled, Output: rt.Stdout, LookupEnv: rt.Env()})
	io.WriteString(rt.Stderr, "\n"+th.Styles.Muted.Render(th.Glyphs.Info+" "+msg)+"\n")
}
