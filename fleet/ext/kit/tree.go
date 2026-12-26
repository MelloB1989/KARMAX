package kit

import (
	"strings"

	"github.com/MelloB1989/karmax/fleet/ext/screen"
)

// Node is a part of a whole that may wait for other parts.
type Node struct {
	ID    string
	After []string // the IDs it waits for
	// Lines draws it in w cells. also is the parts it waits for besides the
	// one it hangs under.
	Lines func(w int, also []string) []string
}

// Tree draws each part under the last part it waits for, so that the order
// of the work reads from top to bottom. A part that waits for itself through
// others is drawn at the root: every part is there exactly once.
func Tree(t *screen.Theme, nodes []Node, w int) []string {
	byID := map[string]int{}
	for i, n := range nodes {
		byID[n.ID] = i
	}
	// depth is the longest way to a part; -1 while it is being measured.
	depth := map[int]int{}
	var measure func(i int) int
	measure = func(i int) int {
		if d, ok := depth[i]; ok {
			return d
		}
		depth[i] = -1
		d := 0
		for _, a := range nodes[i].After {
			if j, ok := byID[a]; ok {
				if x := measure(j); x >= 0 {
					d = max(d, x+1)
				}
			}
		}
		depth[i] = d
		return d
	}
	kids := map[int][]int{}
	also := make([][]string, len(nodes))
	var roots []int
	for i := range nodes {
		measure(i)
	}
	for i, n := range nodes {
		parent := -1
		for _, a := range n.After {
			if j, ok := byID[a]; ok && depth[j] < depth[i] && (parent < 0 || depth[j] > depth[parent]) {
				parent = j
			}
		}
		for _, a := range n.After {
			if j, ok := byID[a]; !ok || j != parent {
				also[i] = append(also[i], a)
			}
		}
		if parent < 0 {
			roots = append(roots, i)
		} else {
			kids[parent] = append(kids[parent], i)
		}
	}
	var out []string
	var draw func(i int, first, rest string)
	draw = func(i int, first, rest string) {
		under := rest
		if len(kids[i]) > 0 {
			under += "│"
		}
		for k, l := range nodes[i].Lines(max(10, w-Width(first)), also[i]) {
			p := first
			if k > 0 {
				p = under + strings.Repeat(" ", max(0, Width(first)-Width(under)))
			}
			out = append(out, Paint(t.Line, p)+l)
		}
		for k, j := range kids[i] {
			if k == len(kids[i])-1 {
				draw(j, rest+"└─ ", rest+"   ")
			} else {
				draw(j, rest+"├─ ", rest+"│  ")
			}
		}
	}
	for _, i := range roots {
		draw(i, "", "")
	}
	return out
}
