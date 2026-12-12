package view

import (
	"slices"
	"sort"
	"strings"
)

// Node is a file or a folder of a plan. Folder paths end in a slash; a
// folder that only holds one other folder is merged with it, so a collapsed
// row names the deepest folder that still bundles its files.
type Node struct {
	Path   string
	Dir    bool
	Index  int   // file index (files only)
	Files  []int // every file below a folder, in plan order
	Kids   []*Node
	Parent *Node
}

// Tree groups file paths by folder.
type Tree struct {
	Root  *Node
	byDir map[string]*Node
}

// NewTree builds the folder tree of slash-separated paths.
func NewTree(paths []string) *Tree {
	root := &Node{Dir: true}
	t := &Tree{Root: root, byDir: map[string]*Node{}}
	dirs := map[string]*Node{"": root}
	for i, p := range paths {
		parent := root
		segs := strings.Split(p, "/")
		for j := 0; j < len(segs)-1; j++ {
			key := strings.Join(segs[:j+1], "/") + "/"
			d, ok := dirs[key]
			if !ok {
				d = &Node{Path: key, Dir: true, Parent: parent}
				parent.Kids = append(parent.Kids, d)
				dirs[key] = d
			}
			parent = d
		}
		parent.Kids = append(parent.Kids, &Node{Path: p, Index: i, Parent: parent})
	}
	for _, k := range root.Kids {
		compress(k)
	}
	fill(root)
	t.index(root)
	return t
}

func compress(n *Node) {
	if !n.Dir {
		return
	}
	for len(n.Kids) == 1 && n.Kids[0].Dir {
		only := n.Kids[0]
		n.Path, n.Kids = only.Path, only.Kids
		for _, k := range n.Kids {
			k.Parent = n
		}
	}
	for _, k := range n.Kids {
		compress(k)
	}
}

func fill(n *Node) []int {
	if !n.Dir {
		return []int{n.Index}
	}
	n.Files = nil
	for _, k := range n.Kids {
		n.Files = append(n.Files, fill(k)...)
	}
	return n.Files
}

func (t *Tree) index(n *Node) {
	if n.Dir && n != t.Root {
		t.byDir[n.Path] = n
	}
	for _, k := range n.Kids {
		t.index(k)
	}
}

// Rows lists what is visible: files, and folders that are not open.
func (t *Tree) Rows(open map[string]bool) []*Node {
	var out []*Node
	var walk func(n *Node)
	walk = func(n *Node) {
		for _, k := range n.Kids {
			if k.Dir && open[k.Path] {
				walk(k)
				continue
			}
			out = append(out, k)
		}
	}
	walk(t.Root)
	return out
}

// Folder returns the folder node for a path ending in a slash.
func (t *Tree) Folder(p string) *Node { return t.byDir[p] }

// Open picks the folders to expand so that at most budget rows show:
// cheap expansions first, so single files stay visible and large folders
// stay bundled. The top level always shows.
func (t *Tree) Open(budget int) map[string]bool {
	open := map[string]bool{}
	rows := len(t.Rows(open))
	for {
		var best *Node
		bestCost := 0
		for _, n := range t.Rows(open) {
			if !n.Dir {
				continue
			}
			cost := len(n.Kids) - 1
			if rows+cost > budget && cost > 0 {
				continue
			}
			if best == nil || cost < bestCost {
				best, bestCost = n, cost
			}
		}
		if best == nil {
			return open
		}
		open[best.Path] = true
		rows += bestCost
	}
}

// All opens every folder.
func (t *Tree) All() map[string]bool {
	open := map[string]bool{}
	for p := range t.byDir {
		open[p] = true
	}
	return open
}

// Filter lists the files whose path contains q (case-insensitive), as rows.
func (t *Tree) Filter(paths []string, q string) []*Node {
	q = strings.ToLower(q)
	var out []*Node
	var walk func(n *Node)
	walk = func(n *Node) {
		for _, k := range n.Kids {
			if k.Dir {
				walk(k)
			} else if strings.Contains(strings.ToLower(paths[k.Index]), q) {
				out = append(out, k)
			}
		}
	}
	walk(t.Root)
	sort.SliceStable(out, func(i, j int) bool { return out[i].Index < out[j].Index })
	return out
}

// Item is a row of the review's list: a node, how deep it is indented and
// the open folder its name is relative to.
type Item struct {
	Node  *Node
	Depth int
	Base  string
}

// Name is the node's path below the folder it is listed in.
func (i Item) Name() string { return strings.TrimPrefix(i.Node.Path, i.Base) }

// Bundles reports whether the node is a folder with a row of its own; a
// folder that holds a single file never is, the file's name carries it.
func (n *Node) Bundles() bool { return n.Dir && n.Path != "" && len(n.Files) > 1 }

// Folder is the closest folder above n with a row of its own, or nil.
func (n *Node) Folder() *Node {
	for p := n.Parent; p != nil; p = p.Parent {
		if p.Bundles() {
			return p
		}
	}
	return nil
}

// Flat lists every file with its full path, in plan order.
func (t *Tree) Flat() []Item {
	out := make([]Item, len(t.Root.Files))
	var walk func(n *Node)
	walk = func(n *Node) {
		if !n.Dir {
			out[n.Index] = Item{Node: n}
		}
		for _, k := range n.Kids {
			walk(k)
		}
	}
	walk(t.Root)
	return out
}

// List shows the tree like a file manager: folders first, the contents of
// open ones indented below their row.
func (t *Tree) List(open map[string]bool) []Item {
	var out []Item
	var walk func(n *Node, depth int, base string)
	walk = func(n *Node, depth int, base string) {
		folders, files := n.entries()
		for _, k := range folders {
			out = append(out, Item{k, depth, base})
			if open[k.Path] {
				walk(k, depth+1, k.Path)
			}
		}
		for _, k := range files {
			out = append(out, Item{k, depth, base})
		}
	}
	walk(t.Root, 0, "")
	return out
}

// entries are the rows directly below a folder.
func (n *Node) entries() (folders, files []*Node) {
	for _, k := range n.Kids {
		if k.Bundles() {
			folders = append(folders, k)
			continue
		}
		for k.Dir {
			k = k.Kids[0]
		}
		files = append(files, k)
	}
	return folders, files
}

// OpenList picks the folders List starts with open: the cheapest first,
// while the list stays within budget rows. Neighbors of the same size open
// together or not at all.
func (t *Tree) OpenList(budget int) map[string]bool {
	open := map[string]bool{}
	cost := func(n *Node) int { fo, fi := n.entries(); return len(fo) + len(fi) }
	closed, files := t.Root.entries()
	rows := len(closed) + len(files)
	for {
		var best []*Node
		for _, n := range closed {
			if rows+cost(n) > budget {
				continue
			}
			var group []*Node
			for _, k := range closed {
				if k.Folder() == n.Folder() && cost(k) == cost(n) {
					group = append(group, k)
				}
			}
			if rows+len(group)*cost(n) <= budget && (best == nil || cost(n) < cost(best[0])) {
				best = group
			}
		}
		if best == nil {
			return open
		}
		var rest []*Node
		for _, n := range closed {
			if !slices.Contains(best, n) {
				rest = append(rest, n)
				continue
			}
			open[n.Path] = true
			rows += cost(n)
			inner, _ := n.entries()
			rest = append(rest, inner...)
		}
		closed = rest
	}
}
