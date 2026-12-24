package agent

import (
	"slices"

	"github.com/MelloB1989/karmax/internal/tools"
)

// readOnlyNames are the names of the tools a turn has that only read, for
// memory to name when something it holds can be looked up now
// (KARMAX_MEMORY_LIVE).
func readOnlyNames(held []tools.ToolManifest, lent []tools.Tool) []string {
	var out []string
	add := func(m tools.ToolManifest) {
		if m.ReadOnly && !slices.Contains(out, m.Name) {
			out = append(out, m.Name)
		}
	}
	for _, m := range held {
		add(m)
	}
	for _, t := range lent {
		add(t.Manifest())
	}
	return out
}
