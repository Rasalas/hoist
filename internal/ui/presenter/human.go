package presenter

import (
	"fmt"
	"io"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/rasalas/hoist/internal/app"
	"github.com/rasalas/hoist/internal/deploy"
	"github.com/rasalas/hoist/internal/gitdiff"
	"github.com/rasalas/hoist/internal/meta"
	"github.com/rasalas/hoist/internal/remote"
	"github.com/rasalas/hoist/internal/snapshot"
	"github.com/rasalas/hoist/internal/task"
	"github.com/rasalas/hoist/internal/ui/format"
	"github.com/rasalas/hoist/internal/ui/theme"
	"github.com/rasalas/hoist/internal/ui/tui"
	"github.com/rasalas/hoist/internal/ui/view"
)

// human prints cards into scrollback. With anim (an interactive terminal)
// a live region shows spinners and progress; otherwise progress is one
// line per step, for logs and pipes.
type human struct {
	mu     sync.Mutex
	th     theme.Theme
	out    io.Writer
	errw   io.Writer
	width  int
	height func() int
	anim   bool
	now    func() time.Time

	live  *tui.Live
	notes []view.Part // warnings while connecting, shown in the next target card
	step  func(deploy.Event)
	prog  *tui.Progress
	copy  copyState
	task  taskState
	count countState
}

// countState throttles the lines of counted progress without a live region.
type countState struct {
	text  string
	done  int
	start time.Time
	last  time.Time // the last line; zero before the first
	tenth int       // done*10/total at the last line
}

// Counted progress without a live region: nothing for countQuiet, then a
// line per tenth done or after countEvery, whichever comes first.
const (
	countQuiet = 2 * time.Second
	countEvery = 10 * time.Second
)

// taskState is the running task; mu guards it for the live region's goroutine.
type taskState struct {
	mu    sync.Mutex
	head  string
	tail  []string
	start time.Time
}

// copyState is the progress of hoist backup; mu guards cur, which the
// live region reads on its own goroutine.
type copyState struct {
	mu     sync.Mutex
	cur    snapshot.Progress
	listed bool
	last   time.Time // the last progress line, at first the start of the run
}

func (h *human) clock() time.Time {
	if h.now == nil {
		return time.Now()
	}
	return h.now()
}

func (h *human) Emit(e app.Event) {
	h.mu.Lock()
	defer h.mu.Unlock()
	th := h.th
	switch e := e.(type) {
	case app.Header:
		fmt.Fprintln(h.out, view.Header(th, e.Command, sep(th, e.Context), h.width))
		fmt.Fprintln(h.out)
	case app.Busy:
		if !h.anim {
			h.countLine(e)
			return
		}
		h.spin(busyText(th, e))
	case app.Idle:
		h.count = countState{}
		h.stop()
	case app.Warn:
		if !e.Now {
			h.notes = append(h.notes, view.Warn(th, e.Text))
			return
		}
		defer h.pause()()
		warnLine(th, h.errw, e.Text)
	case app.Info:
		if !e.Now {
			h.notes = append(h.notes, view.Note(th, e.Text))
			return
		}
		defer h.pause()()
		fmt.Fprintln(h.out, th.Styles.Muted.Render(e.Text))
	case app.Pass:
		passLine(th, h.out, e.Text)
	case app.Fail:
		defer h.pause()()
		failLines(th, h.errw, e)
	case app.Line:
		line(th, h.out, e)
	case app.Remark:
		h.stop()
		fmt.Fprintln(h.out, th.Styles.Muted.Render(e.Text))
		if e.Gap {
			fmt.Fprintln(h.out)
		}
	case app.CommandLine:
		h.stop()
		fmt.Fprintln(h.out, th.Styles.Muted.Render("$")+" "+th.Styles.Command.Render(e.Text))
		if e.About != "" {
			for _, l := range view.Parts(th, []view.Part{view.Muted(e.About)}, max(0, h.width-3)) {
				fmt.Fprintln(h.out, "  "+l)
			}
		}
		fmt.Fprintln(h.out)
	case app.TargetCard:
		t := e.Target
		h.print(view.TargetCard(th, view.Target{Live: t.Live, Env: t.Env, Name: t.Name, URL: t.URL, Source: t.Source,
			Status: parts(th, e.Status), Notes: h.notes}, h.width))
		h.notes = nil
	case app.PlanCard:
		if e.Asks && h.anim { // the inline review draws the plan and leaves it behind
			h.stop()
			return
		}
		h.print(view.PlanCard(th, viewPlan(th, e.Plan, h.width), h.width))
	case app.Message:
		h.print(message(th, e, h.width))
	case app.Diff:
		h.stop()
		for _, l := range view.DiffLines(th, e.Text, h.width, 0) {
			fmt.Fprintln(h.out, l)
		}
		fmt.Fprintln(h.out)
	case app.RunStart:
		h.stop()
		if h.anim {
			h.live = tui.StartLive(h.out, th, h.width)
			h.prog = tui.NewProgress(th, h.live, h.width, e.Items, e.Temp)
			h.step = h.prog.Event
		} else {
			h.step = plainEvents(th, h.out, len(e.Items), e.Temp)
		}
	case app.RunStep:
		if s := e.Event.Step; s != nil {
			h.stepDone(*s)
		}
		if h.step != nil {
			h.step(e.Event)
		}
	case app.TaskStart:
		h.taskStart(e)
	case app.TaskOutput:
		h.taskOutput(e)
	case app.TaskEnd:
		h.taskEnd(e)
	case app.RunEnd:
		h.step, h.prog = nil, nil
		if h.anim {
			h.stop()
		} else {
			fmt.Fprintln(h.out)
		}
	case app.CopyProgress:
		h.copyProgress(e.Progress)
	case app.Listing:
		listing(th, h.out, e.Entries)
	case app.Report:
		h.report(e.Doc)
	}
}

func busyText(th theme.Theme, b app.Busy) string {
	t := b.Text
	if b.Total > 0 {
		t += fmt.Sprintf("  %d of %d", b.Done, b.Total)
	}
	if len(b.Detail) > 0 {
		t += "  " + sep(th, b.Detail)
	}
	if b.Ellipsis {
		t += " " + th.Glyphs.Ellipsis
	}
	return t
}

// countLine prints counted progress on stderr for logs and pipes, throttled
// so a long run shows it is alive without flooding the log.
func (h *human) countLine(b app.Busy) {
	if b.Total <= 0 {
		return
	}
	now, c := h.clock(), &h.count
	if c.text != b.Text || b.Done < c.done {
		*c = countState{text: b.Text, start: now}
	}
	c.done = b.Done
	tenth := b.Done * 10 / b.Total
	if now.Sub(c.start) < countQuiet || (!c.last.IsZero() && tenth == c.tenth && now.Sub(c.last) < countEvery) {
		return
	}
	c.last, c.tenth = now, tenth
	fmt.Fprintln(h.errw, h.th.Styles.Muted.Render(fmt.Sprintf("%s  %d of %d", b.Text, b.Done, b.Total)))
}

// spin shows a spinner line (only on an interactive terminal).
func (h *human) spin(text string) {
	if !h.anim {
		return
	}
	if h.live == nil {
		h.live = tui.StartLive(h.out, h.th, h.width)
	}
	h.live.Line(text)
}

func (h *human) stop() {
	if h.live != nil {
		h.live.Stop()
		h.live = nil
	}
}

// pause hands the terminal to a prompt or line while the live region runs.
func (h *human) pause() func() {
	if h.live == nil {
		return func() {}
	}
	return h.live.Pause()
}

// print writes a block followed by an empty line.
func (h *human) print(block string) {
	if block == "" {
		return
	}
	h.stop()
	fmt.Fprintln(h.out, block)
	fmt.Fprintln(h.out)
}

func message(th theme.Theme, m app.Message, width int) string {
	st, ts := th.Styles.CardOK, th.Styles.Title
	switch m.Kind {
	case app.MessageFail:
		st, ts = th.Styles.CardFail, th.Styles.Fail.Bold(true)
	case app.MessageWarn:
		st = th.Styles.CardWarn
	case app.MessagePlan:
		st = th.Styles.CardPlan
	}
	return view.Message(th, st, ts.Render(sep(th, m.Title)), parts(th, m.Notes), width)
}

// plainEvents prints one line per finished item for logs and pipes.
func plainEvents(th theme.Theme, w io.Writer, n int, temp bool) func(deploy.Event) {
	stage := deploy.Stage(-1)
	return func(e deploy.Event) {
		if e.Stage >= deploy.StageBuild && e.Status != deploy.Running {
			return // release stages: the title when they start is enough
		}
		if e.Stage != stage && (e.Index < 0 || e.Status != deploy.Running) {
			stage = e.Stage
			title := tui.StageTitle(e.Stage, temp)
			if e.Detail != "" && e.Stage != deploy.StagePrune {
				title += " " + e.Detail
			}
			fmt.Fprintln(w, th.Styles.Muted.Render(title))
		}
		if e.Index < 0 {
			return
		}
		prefix := th.Styles.Muted.Render(fmt.Sprintf("[%d/%d]", e.Index+1, n))
		switch e.Status {
		case deploy.Staged, deploy.Done:
			if e.Status == deploy.Staged || e.Stage != deploy.StageSwap || !temp {
				fmt.Fprintf(w, "  %s %s %s %s\n", prefix, th.Styles.OK.Render(th.Glyphs.OK), e.Item.Op, e.Item.Rel)
			}
		case deploy.Failed:
			fmt.Fprintf(w, "  %s %s %s %s: %v\n", prefix, th.Styles.Fail.Render(th.Glyphs.Fail), e.Item.Op, e.Item.Rel, e.Err)
		case deploy.RolledBack:
			fmt.Fprintf(w, "  %s %s %s restored from the backup\n", prefix, th.Styles.Warn.Render(th.Glyphs.Warn), e.Item.Rel)
		}
	}
}

// copyProgress shows a snapshot being copied: a live region, or a line
// every two seconds.
func (h *human) copyProgress(p snapshot.Progress) {
	th := h.th
	if h.anim {
		h.copy.mu.Lock()
		h.copy.cur = p
		h.copy.mu.Unlock()
		if h.live != nil {
			h.live.Set(h.renderCopy)
		}
		return
	}
	if !h.copy.listed {
		h.copy.listed = true
		fmt.Fprintf(h.out, "found %d %s\n", p.Total, plural(p.Total, "file"))
	}
	if p.Err != nil {
		failLines(th, h.errw, app.Fail{Text: p.Err.Error()})
	}
	if now := h.clock(); now.Sub(h.copy.last) > 2*time.Second || (p.Done == p.Total && p.Total > 0) {
		h.copy.last = now
		fmt.Fprintf(h.out, "copied %d/%d files (%s of %s), %d linked, %d failed\n", p.Done, p.Total, format.Size(p.Bytes), format.Size(p.TotalBytes), p.Linked, p.Failed)
	}
}

// renderCopy draws the live region of hoist backup; Live calls it on its own goroutine.
func (h *human) renderCopy(spin string) []string {
	h.copy.mu.Lock()
	p := h.copy.cur
	h.copy.mu.Unlock()
	th := h.th
	head := spin + " " + th.Styles.Title.Render("Copying") + "  " + th.Styles.Muted.Render(fmt.Sprintf("%d of %d files", p.Done, p.Total))
	if p.Current != "" {
		head += "  " + th.Styles.Muted.Render(th.Glyphs.Sep) + " " + p.Current
	}
	pct := 0.0
	if p.TotalBytes > 0 {
		pct = float64(p.Bytes) / float64(p.TotalBytes)
	}
	info := fmt.Sprintf("%s of %s %s %d linked", format.Size(p.Bytes), format.Size(p.TotalBytes), th.Glyphs.Sep, p.Linked)
	if p.Failed > 0 {
		info += fmt.Sprintf(" %s %d failed", th.Glyphs.Sep, p.Failed)
	}
	return []string{head, "  " + view.ProgressBar(th, pct, max(10, min(40, h.width-40))) + "  " + th.Styles.Muted.Render(info),
		"  " + view.Hint(th, h.width-2, "ctrl+c", "stop (the copied files are kept)")}
}

// listing prints hoist ls.
func listing(th theme.Theme, w io.Writer, entries []remote.Entry) {
	for _, e := range entries {
		size := format.Size(e.Size)
		name := e.Name
		kind := "file"
		if e.IsDir {
			size, name, kind = "-", th.Styles.Folder.Render(e.Name+"/"), "dir"
		}
		if e.IsLink {
			kind = "link"
			if e.LinkTarget != "" {
				name += " -> " + e.LinkTarget
			}
		}
		mod := "-"
		if !e.ModTime.IsZero() {
			mod = e.ModTime.Local().Format("2006-01-02 15:04")
		}
		fmt.Fprintf(w, "%-4s  %9s  %16s  %s\n", kind, size, mod, name)
	}
}

// report prints the documents that are tables for people.
func (h *human) report(doc any) {
	w := h.out
	switch d := doc.(type) {
	case *app.BackupList:
		if len(d.Backups) == 0 {
			fmt.Fprintln(w, "No backups in "+d.Dir)
			return
		}
		fmt.Fprintf(w, "%-32s  %-12s  %-8s  %-12s  %-7s  %5s  %s\n", "ID", "TARGET", "KIND", "STATE", "COMMIT", "FILES", "NOTE")
		for _, m := range d.Backups {
			note := ""
			switch {
			case m.RolledBackBy != "":
				note = "rolled back by " + m.RolledBackBy
			case m.RollsBack != "":
				note = "undid " + m.RollsBack
			case m.Snapshot != "":
				note = "restored " + m.Snapshot
			}
			fmt.Fprintf(w, "%-32s  %-12s  %-8s  %-12s  %-7s  %5d  %s\n", m.ID, m.Target, m.Kind, m.State, orDash(gitdiff.Short(m.Commit)), len(m.Entries), note)
		}
	case *app.SnapshotList:
		if len(d.Snapshots) == 0 {
			fmt.Fprintln(w, "No snapshots in "+d.Store.Dir)
			return
		}
		fmt.Fprintf(w, "%-32s  %-12s  %-10s  %6s  %9s  %-7s  %s\n", "ID", "TARGET", "STATE", "FILES", "SIZE", "MARKER", "NOTE")
		for _, m := range d.Snapshots {
			state := "complete"
			if !m.Complete {
				state = "incomplete"
			}
			commit := "-"
			if mk, err := meta.ParseMarker(m.Marker); err == nil {
				commit = gitdiff.Short(mk.Commit)
			}
			var notes []string
			if m.Archive {
				notes = append(notes, "archive")
			}
			if !m.Full() {
				notes = append(notes, "paths: "+strings.Join(m.Paths, ", "))
			}
			if len(m.Excludes) > 0 {
				notes = append(notes, "excludes: "+strings.Join(m.Excludes, ", "))
			}
			fmt.Fprintf(w, "%-32s  %-12s  %-10s  %6d  %9s  %-7s  %s\n", m.ID, m.Target, state, len(m.Files), format.Size(m.Bytes()), commit, strings.Join(notes, "; "))
		}
	case *app.PruneReport:
		for _, id := range d.Removed {
			fmt.Fprintln(w, "removed "+id)
		}
		fmt.Fprintf(w, "Removed %d %s of %s; kept the newest %d complete ones and everything after them.\n", len(d.Removed), plural(len(d.Removed), "snapshot"), d.Target, d.Keep)
	}
}

func orDash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

// plural picks the singular or plural form; with one form it appends "s".
func plural(n int, forms ...string) string {
	if n == 1 {
		return forms[0]
	}
	if len(forms) > 1 {
		return forms[1]
	}
	return forms[0] + "s"
}

// Inline task output keeps this many lines under the spinner; a failure
// prints up to failTail into scrollback.
const (
	liveTail = 5
	failTail = 30
)

func viewTaskState(s task.Status) view.TaskState {
	switch s {
	case task.Done:
		return view.TaskDone
	case task.Warned:
		return view.TaskWarned
	case task.Skipped:
		return view.TaskSkipped
	}
	return view.TaskFailed
}

func (h *human) taskStart(e app.TaskStart) {
	th := h.th
	head := view.TaskHead(th, e.Index, e.Total, e.Spec.Name)
	if !h.anim {
		fmt.Fprintln(h.out, "==> "+head)
		return
	}
	h.task.mu.Lock()
	h.task.head, h.task.tail, h.task.start = head, nil, h.clock()
	h.task.mu.Unlock()
	if h.live == nil {
		h.live = tui.StartLive(h.out, th, h.width)
	}
	h.live.Set(h.renderTask)
}

func (h *human) taskOutput(e app.TaskOutput) {
	if !h.anim {
		fmt.Fprintln(h.out, "    "+e.Line)
		return
	}
	h.task.mu.Lock()
	h.task.tail = append(h.task.tail, e.Line)
	if len(h.task.tail) > failTail {
		h.task.tail = h.task.tail[len(h.task.tail)-failTail:]
	}
	h.task.mu.Unlock()
	if h.live != nil {
		h.live.Set(h.renderTask)
	}
}

func (h *human) taskEnd(e app.TaskEnd) {
	th := h.th
	r := e.Result
	line := view.TaskLine(th, viewTaskState(r.Status), r.Name, r.Error, r.Took())
	if !h.anim {
		fmt.Fprintln(h.out, "    "+line)
		return
	}
	h.task.mu.Lock()
	tail := h.task.tail
	h.task.mu.Unlock()
	resume := h.pause()
	fmt.Fprintln(h.out, line)
	if r.Status == task.Failed || r.Status == task.Warned || e.KeepOutput {
		for _, l := range view.TaskTail(th, tail, h.width) {
			fmt.Fprintln(h.out, l)
		}
	}
	resume()
	if h.prog != nil {
		h.prog.Show()
	}
}

// stepDone prints a finished release step like a finished task.
func (h *human) stepDone(s deploy.Step) {
	line := view.StepLine(h.th, stepText(h.th, s), s.Took)
	if !h.anim {
		fmt.Fprintln(h.out, "  "+line)
		return
	}
	resume := h.pause()
	fmt.Fprintln(h.out, line)
	resume()
}

// stepText says what a release step did.
func stepText(th theme.Theme, s deploy.Step) string {
	switch s.Stage {
	case deploy.StageRelease:
		switch {
		case s.Kept == 0:
			return "Uploaded " + count(s.Files, "file") + " (" + format.Size(s.Bytes) + ")"
		case s.Files == 0:
			return "Copied " + count(s.Kept, "file") + " from the live release, none changed"
		}
		return "Uploaded " + count(s.Files, "changed file") + " (" + format.Size(s.Bytes) + "), copied " + strconv.Itoa(s.Kept) + " from the live release"
	case deploy.StageShared:
		return "Linked shared " + strings.Join(s.Items, " "+th.Glyphs.Sep+" ")
	case deploy.StageSwitch:
		return "Switched current to " + s.Detail
	case deploy.StagePrune:
		return "Removed " + count(len(s.Items), "old release") + ": " + strings.Join(s.Items, ", ")
	}
	return tui.StageTitle(s.Stage, false)
}

func count(n int, what string) string { return fmt.Sprintf("%d %s", n, plural(n, what)) }

// renderTask draws the running task; Live calls it on its own goroutine.
func (h *human) renderTask(spin string) []string {
	h.task.mu.Lock()
	defer h.task.mu.Unlock()
	tail := h.task.tail
	if len(tail) > liveTail {
		tail = tail[len(tail)-liveTail:]
	}
	return view.TaskRunning(h.th, spin, h.task.head, h.clock().Sub(h.task.start), tail, h.width)
}
