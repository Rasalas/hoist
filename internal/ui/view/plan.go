package view

import (
	"fmt"
	"path"
	"strconv"
	"strings"

	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
	"github.com/rasalas/hoist/internal/ui/format"
	"github.com/rasalas/hoist/internal/ui/theme"
)

// Sym is the change symbol of a plan row.
type Sym int

const (
	Added Sym = iota
	Modified
	Renamed
	Removed
	NewFolder
)

// File is one row of a plan.
type File struct {
	Path    string
	OldPath string // renames
	Sym     Sym
	Add     int
	Del     int
	Lines   bool // Add and Del are known; otherwise the size is shown
	Size    int64
	Include bool   // deployed through an include pattern: size, muted
	Drift   string // why the server copy blocks this file
	Off     bool   // not part of the run (deselected, or a delete that is not armed)
	CaseOf  string // a delete that goes with the case-only rename to this path
	Risky   string // the pattern that makes an upload risky
	// Overlay marks a row added because the marker records the path as
	// uploaded uncommitted; such a delete is selected only on its own row.
	Overlay bool
	// Gone marks the delete of an ignored copy that is no longer in git; it
	// too is selected only on its own row.
	Gone   bool
	Pulled bool // merged with the server's change by hoist pull
	Kept   bool // with Pulled: hoist pull --ours kept the local version instead
	// LineEndings marks an upload that changes only line endings.
	LineEndings bool
	// Conflict is the line of the first unresolved conflict block, 0 without one.
	Conflict int
}

// DefaultBudget is how many rows a plan shows before it groups by folder.
const DefaultBudget = 20

// Plan is the plan card.
type Plan struct {
	Title      string // "Plan", "Rollback", "Edit"
	Meta       []string
	Files      []File // uploads
	Deletes    []File
	DeleteNote string // explains unarmed deletes
	Notes      []Part
	Body       []string // pre-rendered lines below the rows (the diff of hoist edit)
	Empty      string   // shown instead of rows when there is nothing to do
	Flat       bool     // every file, no grouping
	Budget     int
	// Steps are the release lines below the rows: shared paths and the tasks per hook.
	Steps []Step
}

// Step is one line of a release plan: "Before  laravel:migrate ! mutates database".
type Step struct {
	Label string
	Items []StepItem
}

// StepItem is a task or shared path; Destructive tasks get a badge.
type StepItem struct {
	Name        string
	Destructive bool
}

// StepLines renders the release steps with aligned labels.
func StepLines(th theme.Theme, steps []Step, w int) []string {
	st, g := th.Styles, th.Glyphs
	lw := 0
	for _, s := range steps {
		lw = max(lw, lipgloss.Width(s.Label))
	}
	var out []string
	for _, s := range steps {
		var names []string
		for _, it := range s.Items {
			n := it.Name
			if it.Destructive {
				n = st.Warn.Render(n + " " + g.Warn + " mutates database")
			}
			names = append(names, n)
		}
		out = append(out, Fit(th, st.Muted.Render(Pad(s.Label, lw))+"  "+strings.Join(names, st.Muted.Render(" "+g.Sep+" ")), w))
	}
	return out
}

// Summary is "6 files · 64.0 KB" for the files that take part.
func Summary(th theme.Theme, files []File) string {
	n, size := 0, int64(0)
	for _, f := range files {
		if !f.Off {
			n++
			size += f.Size
		}
	}
	return fmt.Sprintf("%d %s %s %s", n, plural(n, "file"), th.Glyphs.Sep, format.Size(size))
}

func plural(n int, s string) string {
	if n == 1 {
		return s
	}
	return s + "s"
}

// Section is a grouped list of files: the rows a card or list shows.
type Section struct {
	Files []File
	Tree  *Tree
	Open  map[string]bool
}

// NewSection groups files so that about budget rows show (flat: all of them).
func NewSection(files []File, budget int, flat bool) *Section {
	paths := make([]string, len(files))
	for i, f := range files {
		paths[i] = f.Path
	}
	s := &Section{Files: files, Tree: NewTree(paths)}
	switch {
	case flat:
		s.Open = s.Tree.All()
	default:
		if budget <= 0 {
			budget = DefaultBudget
		}
		s.Open = s.Tree.Open(budget)
	}
	return s
}

// Rows returns the visible rows.
func (s *Section) Rows() []*Node { return s.Tree.Rows(s.Open) }

// Row is a rendered-ready plan row.
type Row struct {
	Sym   string // styled
	Name  string // styled path, folder name or rename
	NameW int
	A, D  string // styled number columns
	AW    int
	DW    int
	Off   bool
	Drift string
	// Conflict says that the file has conflict markers, shown below the row.
	Conflict string
	Dir      bool
	Note     string // plain text, muted after the name; NameW includes it
	Risky    string // why the file is risky, shown below the row
	Hint     string // muted line below the row
	// Short is a folder's name without its count, for a column too narrow for both.
	Short string
	// Indent is how many cells the review's tree moves the row to the right.
	Indent int
}

// MakeRow computes the cells of a file or folder row.
func MakeRow(th theme.Theme, files []File, n *Node) Row {
	if !n.Dir {
		return fileRow(th, files[n.Index])
	}
	count := fmt.Sprintf("%d %s", len(n.Files), plural(len(n.Files), "file"))
	return folderRow(th, files, n, n.Files, n.Path, count, th.Glyphs.FolderClosed)
}

// ListRow computes the cells of a row of the review: names are relative to
// the open folder above, and folders count and sum what is selected.
func ListRow(th theme.Theme, files []File, it Item, open bool) Row {
	n := it.Node
	var r Row
	if n.Dir {
		var on []int
		for _, i := range n.Files {
			if !files[i].Off {
				on = append(on, i)
			}
		}
		count := Of(len(on), len(n.Files), "file")
		if len(on) == 0 {
			on, count = n.Files, fmt.Sprintf("%d files", len(n.Files))
		}
		glyph := th.Glyphs.FolderClosed
		if open {
			glyph = th.Glyphs.FolderOpen
		}
		r = folderRow(th, files, n, on, it.Name(), count, glyph)
		r.Short = it.Name()
		if open {
			r.Conflict, r.Drift, r.Risky = "", "", "" // the rows below say it
		}
	} else {
		f := files[n.Index]
		f.Path = it.Name()
		if strings.HasPrefix(f.OldPath, it.Base) {
			f.OldPath = strings.TrimPrefix(f.OldPath, it.Base)
		}
		r = fileRow(th, f)
	}
	r.Indent = 2 * it.Depth
	return r
}

// Of is "16 of 17 files", or "17 files" for all of them.
func Of(n, all int, what string) string {
	if n == all {
		return fmt.Sprintf("%d %s", n, plural(n, what))
	}
	return fmt.Sprintf("%d of %d %s", n, all, plural(all, what))
}

// folderRow sums the files in sum; conflicts, drift and risky files count for all of n.
func folderRow(th theme.Theme, files []File, n *Node, sum []int, name, count, glyph string) Row {
	st, g := th.Styles, th.Glyphs
	var add, del int
	var size int64
	lines, off := false, true
	for _, i := range sum {
		f := files[i]
		size += f.Size
		if f.Lines && !f.Include {
			add, del, lines = add+f.Add, del+f.Del, true
		}
		off = off && f.Off
	}
	r := Row{Dir: true, Off: off, Sym: st.Muted.Render(glyph)}
	r.Name = st.Folder.Render(name) + "  " + st.Muted.Render(count)
	r.NameW = lipgloss.Width(name) + 2 + len(count)
	if off {
		r.Name = st.RowOff.Render(name + "  " + count)
	}
	if lines {
		r.A, r.D = num(th, add, "+", off), num(th, -del, g.Removed, off)
	} else {
		r.A = st.Muted.Render(format.Size(size))
	}
	for _, i := range n.Files {
		if files[i].Drift != "" {
			r.Drift = "files below changed on the server"
		}
		if files[i].Conflict > 0 {
			r.Conflict = "unresolved conflict markers below"
		}
		if files[i].Risky != "" {
			r.Risky = "risky files below"
		}
	}
	r.AW, r.DW = lipgloss.Width(r.A), lipgloss.Width(r.D)
	return r
}

func fileRow(th theme.Theme, f File) Row {
	st, g := th.Styles, th.Glyphs
	r := Row{Off: f.Off, Drift: f.Drift}
	if f.Conflict > 0 {
		r.Conflict = ConflictLine(f.Conflict)
	}
	if f.Risky != "" {
		r.Risky = RiskyLine(f.Risky)
	}
	sym, style := g.Modified, st.SymMod
	switch f.Sym {
	case Added:
		sym, style = g.Added, st.SymAdd
	case Renamed:
		sym, style = g.Renamed, st.SymRename
	case Removed:
		sym, style = g.Removed, st.SymDel
	case NewFolder:
		sym, style = g.Added, st.SymAdd
	}
	if f.Off {
		style = st.RowOff
	}
	r.Sym = style.Render(sym)
	r.Name, r.NameW = f.Path, lipgloss.Width(f.Path)
	if f.Sym == Renamed && f.OldPath != "" {
		r.Name = f.OldPath + " " + g.Renamed + " " + f.Path
		r.NameW = lipgloss.Width(r.Name)
	}
	switch {
	case f.CaseOf != "":
		r.Note = "(old case of " + f.CaseOf + ")"
	case f.ByHand():
		r.Hint = f.ByHandHint()
	case f.Pulled && f.Conflict > 0: // not merged yet, the line below says it
	case f.Pulled && f.Kept:
		r.Note = "(" + KeptNote + ")"
	case f.Pulled:
		r.Note = "(" + PulledNote + ")"
	case f.Overlay:
		r.Note = "(was uncommitted)"
	case f.LineEndings:
		r.Note = "(line endings only)"
	}
	if r.Note != "" {
		r.NameW += 1 + lipgloss.Width(r.Note)
	}
	switch {
	case f.Sym == NewFolder:
		r.A = st.Muted.Render("new folder")
	case f.Lines && !f.Include:
		r.A, r.D = num(th, f.Add, "+", f.Off), num(th, -f.Del, g.Removed, f.Off)
	default:
		r.A = st.Muted.Render(format.Size(f.Size))
	}
	r.AW, r.DW = lipgloss.Width(r.A), lipgloss.Width(r.D)
	return r
}

func num(th theme.Theme, n int, sign string, off bool) string {
	if n == 0 {
		// A grey 0 keeps both number columns a straight edge.
		return th.Styles.Subtle.Render("0")
	}
	style := th.Styles.NumAdd
	if n < 0 {
		n, style = -n, th.Styles.NumDel
	}
	if off {
		style = th.Styles.RowOff
	}
	return style.Render(sign + strconv.Itoa(n))
}

// PulledNote marks a row hoist pull merged with the server's change.
const PulledNote = "merged with the server"

// KeptNote marks a row whose local version hoist pull --ours kept.
const KeptNote = "replaces the server's change"

// PulledHint is the line below a row p merged in the review.
const PulledHint = "merged with the server's change; enter shows what came from the server"

// ByHand reports whether the row is a delete that a person selects only on
// its own row, never through a folder or by arming deletes.
func (f File) ByHand() bool { return f.Sym == Removed && (f.Overlay || f.Gone) }

// ByHandHint says why.
func (f File) ByHandHint() string {
	if f.Gone {
		return "no longer in git"
	}
	return "uploaded uncommitted, not in git"
}

// ConflictLine says where a file's conflict markers start.
func ConflictLine(line int) string {
	return fmt.Sprintf("unresolved conflict markers, line %d", line)
}

// RiskyLine explains a risky row.
func RiskyLine(pattern string) string { return "risky: matches " + pattern }

// Layout fixes the column widths of a set of rows.
type Layout struct {
	NameW, AW, DW int
}

// Columns sizes the name column to the longest name, shrunk to fit avail cells
// (0: unlimited) next to the right-aligned number columns.
func Columns(rows []Row, avail int) Layout {
	var l Layout
	for _, r := range rows {
		l.NameW, l.AW, l.DW = max(l.NameW, r.NameW+r.Indent), max(l.AW, r.AW), max(l.DW, r.DW)
	}
	if avail > 0 {
		l.NameW = max(8, min(l.NameW, avail-2-l.numW()))
	}
	return l
}

func (l Layout) numW() int {
	w := 0
	if l.AW > 0 {
		w += 2 + l.AW
	}
	if l.DW > 0 {
		w += 2 + l.DW
	}
	return w
}

// Width is how wide Render's lines are, the symbol included.
func (l Layout) Width() int { return 2 + l.NameW + l.numW() }

// Render lays out one row: symbol, name, then the number columns.
func (l Layout) Render(th theme.Theme, r Row, focus bool) string {
	note := ""
	if r.Indent > 0 {
		l.NameW = max(8, l.NameW-r.Indent)
	}
	if r.Note != "" {
		r.NameW -= 1 + lipgloss.Width(r.Note)
		if r.NameW+1+lipgloss.Width(r.Note) <= l.NameW {
			note = " " + th.Styles.Muted.Render(r.Note)
		}
	}
	name := r.Name
	if r.NameW > l.NameW {
		name = shorten(th, r, l.NameW)
	} else if !r.Dir && !r.Off {
		name = styledPath(th, r.Name, focus)
	} else if !r.Dir {
		name = th.Styles.RowOff.Render(r.Name)
	}
	line := strings.Repeat(" ", r.Indent) + r.Sym + " " + Pad(name+note, l.NameW)
	if l.AW > 0 {
		line += "  " + LPad(r.A, l.AW)
	}
	if l.DW > 0 {
		line += "  " + LPad(r.D, l.DW)
	}
	return strings.TrimRight(line, " ")
}

// shorten cuts a name that does not fit, keeping the file name.
func shorten(th theme.Theme, r Row, w int) string {
	st := th.Styles
	plain := ansi.Strip(r.Name)
	if r.Dir {
		if r.Short == "" {
			return st.Folder.Render(format.LeftTruncate(plain, w, th.Glyphs.Ellipsis))
		}
		count := strings.TrimPrefix(plain, r.Short)
		if lipgloss.Width(th.Glyphs.Ellipsis+"/"+path.Base(r.Short)+"/"+count) > w {
			count = ""
		}
		name := format.LeftTruncate(r.Short, w-lipgloss.Width(count), th.Glyphs.Ellipsis)
		if r.Off {
			return st.RowOff.Render(name + count)
		}
		return st.Folder.Render(name) + st.Muted.Render(count)
	}
	p := format.LeftTruncate(plain, w, th.Glyphs.Ellipsis)
	if r.Off {
		return st.RowOff.Render(p)
	}
	return styledPath(th, p, false)
}

// styledPath dims the directory and keeps the file name crisp.
func styledPath(th theme.Theme, p string, focus bool) string {
	st := th.Styles
	dir, base := "", p
	if i := strings.LastIndex(p, "/"); i >= 0 {
		dir, base = p[:i+1], p[i+1:]
	}
	bs := st.PathBase
	if focus {
		bs = bs.Bold(true)
	}
	return st.PathDir.Render(dir) + bs.Render(base)
}

// PlanTitle is the first line of the card: the title and the meta line.
func PlanTitle(th theme.Theme, p Plan, w int) string {
	title := th.Styles.Title.Render(p.Title)
	if len(p.Meta) > 0 {
		title += "  " + th.Styles.Muted.Render(strings.Join(p.Meta, " "+th.Glyphs.Sep+" "))
	}
	return Fit(th, title, w)
}

// PlanCard renders the plan behind the brand bar.
func PlanCard(th theme.Theme, p Plan, width int) string {
	st := th.Styles
	w := inner(width)
	lines := []string{PlanTitle(th, p, w)}
	if p.Empty != "" && len(p.Files)+len(p.Deletes) == 0 {
		lines = append(lines, "", Fit(th, p.Empty, w))
	}
	budget := p.Budget
	if budget <= 0 {
		budget = DefaultBudget
	}
	ups := NewSection(p.Files, budget, p.Flat)
	dels := NewSection(p.Deletes, max(4, budget/3), p.Flat)
	var upRows, delRows []Row
	var all []Row
	for _, n := range ups.Rows() {
		upRows = append(upRows, MakeRow(th, p.Files, n))
	}
	for _, n := range dels.Rows() {
		delRows = append(delRows, MakeRow(th, p.Deletes, n))
	}
	all = append(append(all, upRows...), delRows...)
	lay := Columns(all, w)
	emit := func(rows []Row) {
		for _, r := range rows {
			lines = append(lines, lay.Render(th, r, false))
			if r.Conflict != "" {
				lines = append(lines, Fit(th, "  "+st.Fail.Render(th.Glyphs.Warn+" "+r.Conflict), w))
			}
			if r.Drift != "" {
				lines = append(lines, Fit(th, "  "+st.Fail.Render(th.Glyphs.Warn+" "+r.Drift), w))
			}
			if r.Risky != "" {
				lines = append(lines, Fit(th, "  "+st.Warn.Render(th.Glyphs.Warn+" "+r.Risky), w))
			}
			if r.Hint != "" {
				lines = append(lines, Fit(th, "  "+st.Muted.Render(r.Hint), w))
			}
		}
	}
	if len(upRows) > 0 {
		lines = append(lines, "")
		emit(upRows)
	}
	if len(delRows) > 0 {
		lines = append(lines, "")
		emit(delRows)
		if p.DeleteNote != "" {
			lines = append(lines, Lines(th, []Part{Muted("  " + p.DeleteNote)}, w)...)
		}
	}
	if len(p.Steps) > 0 {
		lines = append(lines, "")
		lines = append(lines, StepLines(th, p.Steps, w)...)
	}
	if len(p.Notes) > 0 {
		lines = append(lines, "")
		lines = append(lines, Lines(th, p.Notes, w)...)
	}
	if len(p.Body) > 0 {
		lines = append(lines, "")
		for _, b := range p.Body {
			lines = append(lines, Fit(th, b, w))
		}
	}
	return Card(st.CardPlan, lines)
}
