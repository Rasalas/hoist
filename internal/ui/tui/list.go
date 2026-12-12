package tui

import (
	"slices"

	"github.com/rasalas/hoist/internal/ui/view"
)

// line is one line of the part of the card that scrolls: a file or folder
// row, or text.
type line struct {
	item view.Item // Node is nil for text
	del  bool
	text string
	pad  int  // cells between the card's bar and text
	sub  bool // belongs to the row above
}

// rowRef names a row over rebuilds: the trees keep their nodes.
type rowRef struct {
	node *view.Node
	del  bool
}

// list is the scrolling part of the review card: which folders are open,
// the row under the cursor and the lines in view. It only moves the cursor
// to rows that keys ask for; when a row disappears the cursor waits on a
// related one and returns when the row does.
type list struct {
	flat  bool // the plan fits the budget: full paths, no folder rows
	trees [2]*view.Tree
	open  [2]map[string]bool

	lines  []line
	at     rowRef // the row the person chose
	cursor int    // index into lines; at, or the row that stands in for it
	offset int
	room   int // lines in view
	// scrolled: the person scrolled past the cursor, reading a long diff.
	scrolled bool
}

func newList(p view.Plan) list {
	budget := p.Budget
	if budget <= 0 {
		budget = view.DefaultBudget
	}
	l := list{flat: p.Flat || len(p.Files)+len(p.Deletes) <= budget}
	for i, files := range [][]view.File{p.Files, p.Deletes} {
		paths := make([]string, len(files))
		for j, f := range files {
			paths[j] = f.Path
		}
		l.trees[i] = view.NewTree(paths)
	}
	l.open[0] = l.trees[0].OpenList(budget)
	l.open[1] = l.trees[1].OpenList(max(4, budget/3))
	return l
}

func section(del bool) int {
	if del {
		return 1
	}
	return 0
}

// items are the visible rows of the uploads or the deletes.
func (l *list) items(del bool) []view.Item {
	t := l.trees[section(del)]
	if l.flat {
		return t.Flat()
	}
	return t.List(l.open[section(del)])
}

func (l *list) isOpen(del bool, n *view.Node) bool { return l.open[section(del)][n.Path] }

func (l *list) setOpen(del bool, n *view.Node, open bool) {
	if open {
		l.open[section(del)][n.Path] = true
	} else {
		delete(l.open[section(del)], n.Path)
	}
}

// bundles reports whether the uploads or deletes have folder rows.
func (l *list) bundles(del bool) bool {
	return !l.flat && slices.ContainsFunc(l.trees[section(del)].List(nil), func(it view.Item) bool { return it.Node.Dir })
}

func (l *list) foldable() bool { return l.bundles(false) || l.bundles(true) }

func (l *list) allOpen() bool {
	for i, t := range l.trees {
		for _, it := range t.List(t.All()) {
			if it.Node.Dir && !l.open[i][it.Node.Path] {
				return false
			}
		}
	}
	return true
}

func (l *list) openAll(open bool) {
	for i, t := range l.trees {
		l.open[i] = map[string]bool{}
		if open {
			l.open[i] = t.All()
		}
	}
}

// set replaces the lines and keeps the cursor on its row, at the same
// height on the screen.
func (l *list) set(lines []line) {
	top := l.cursor - l.offset
	l.lines = lines
	l.place()
	l.offset = l.cursor - top
}

// place finds the row for at: itself, the closest folder it is hidden in,
// or with a filter the next row in plan order.
func (l *list) place() {
	l.cursor = 0
	if l.at.node == nil {
		l.cursor = max(0, l.next(-1, 1))
		if n, del := l.current(); n != nil {
			l.at = rowRef{n, del}
		}
		return
	}
	for n := l.at.node; n != nil; n = n.Folder() {
		if i := l.find(rowRef{n, l.at.del}); i >= 0 {
			l.cursor = i
			return
		}
	}
	want := firstFile(l.at.node)
	for i, ln := range l.lines {
		if ln.item.Node == nil {
			continue
		}
		l.cursor = i
		if ln.del && !l.at.del || ln.del == l.at.del && firstFile(ln.item.Node) >= want {
			return
		}
	}
}

func firstFile(n *view.Node) int {
	if n.Dir {
		return slices.Min(n.Files)
	}
	return n.Index
}

func (l *list) find(r rowRef) int {
	return slices.IndexFunc(l.lines, func(ln line) bool { return ln.item.Node == r.node && ln.del == r.del })
}

func (l *list) isRow(i int) bool { return i >= 0 && i < len(l.lines) && l.lines[i].item.Node != nil }

// next is the next row after line i in direction step, or -1.
func (l *list) next(i, step int) int {
	for i += step; i >= 0 && i < len(l.lines); i += step {
		if l.isRow(i) {
			return i
		}
	}
	return -1
}

func (l *list) last() int { return l.next(len(l.lines), -1) }

func (l *list) current() (*view.Node, bool) {
	if !l.isRow(l.cursor) {
		return nil, false
	}
	return l.lines[l.cursor].item.Node, l.lines[l.cursor].del
}

// parent is the row of the folder the cursor's row is in, or -1.
func (l *list) parent() int {
	n, del := l.current()
	if n == nil {
		return -1
	}
	p := n.Folder()
	if p == nil {
		return -1
	}
	return l.find(rowRef{p, del})
}

// stay makes the row under the cursor the chosen one: a key acted on it.
func (l *list) stay() {
	if n, del := l.current(); n != nil {
		l.at = rowRef{n, del}
	}
}

func (l *list) moveTo(i int) {
	if !l.isRow(i) {
		return
	}
	l.cursor = i
	l.stay()
	l.showRow()
}

// subEnd is the last line that belongs to row i alone: hints, its diff.
func (l *list) subEnd(i int) int {
	for i+1 < len(l.lines) && l.lines[i+1].sub {
		i++
	}
	return i
}

// contentEnd is the last line below folder i that is still inside it.
func (l *list) contentEnd(i int) int {
	depth := l.lines[i].item.Depth
	for j := l.next(i, 1); j >= 0 && l.lines[j].del == l.lines[i].del && l.lines[j].item.Depth > depth; j = l.next(j, 1) {
		i = j
	}
	return l.subEnd(i)
}

func (l *list) visible(i int) bool { return i >= l.offset && i < l.offset+l.room }

// show scrolls as little as needed to see lines from to to; from wins when
// there is no room for all of them.
func (l *list) show(from, to int) {
	if to >= l.offset+l.room {
		l.offset = to - l.room + 1
	}
	if from < l.offset {
		l.offset = from
	}
	l.clamp()
}

func (l *list) showRow() { l.show(l.cursor, l.subEnd(l.cursor)) }

func (l *list) clamp() { l.offset = max(0, min(l.offset, len(l.lines)-l.room)) }

func (l *list) page() int { return max(1, l.room-1) }

func (l *list) scroll(by int) {
	old := l.offset
	l.offset += by
	l.clamp()
	l.scrolled = l.scrolled || l.offset != old
}

// nearLines is how far a row may be out of view for the arrows to go there
// at once; across more, such as a long diff, they scroll line by line.
const nearLines = 4

// down moves to the next row; it returns false past the last line.
func (l *list) down() bool {
	end := l.offset + l.room
	if i := l.next(l.cursor, 1); i >= 0 && i < end+nearLines {
		l.moveTo(i)
		return true
	}
	if end < len(l.lines) {
		l.scroll(1)
		return true
	}
	return false
}

func (l *list) up() {
	i := l.next(l.cursor, -1)
	switch {
	case l.cursor < l.offset: // reading below the row
		l.scroll(-1)
	case i >= 0 && i >= l.offset-nearLines:
		l.moveTo(i)
	case l.offset > 0:
		l.scroll(-1)
	}
}

func (l *list) pageDown() {
	if l.offset+l.room >= len(l.lines) {
		l.moveTo(l.last())
		return
	}
	l.scroll(l.page())
	if !l.visible(l.cursor) {
		if i := l.next(l.offset-1, 1); l.visible(i) {
			l.cursor = i
			l.stay()
		}
	}
}

func (l *list) pageUp() {
	if l.offset == 0 {
		l.moveTo(l.next(-1, 1))
		return
	}
	l.scroll(-l.page())
	if !l.visible(l.cursor) {
		if i := l.next(l.offset+l.room, -1); l.visible(i) {
			l.cursor = i
			l.stay()
		}
	}
}
