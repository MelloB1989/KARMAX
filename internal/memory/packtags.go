package memory

import (
	"strings"

	"github.com/MelloB1989/karmax/internal/switches"
)

// TagPinned marks a pinned memory, for a reader that finds memories by tag: no
// store can be asked for its pins.
const TagPinned = "pinned"

// packTags are the tags a pack finds a memory by (internal/pack): its work, its
// repository and its pin. None until packs are on.
func packTags(e MemoryEntry) []string {
	if !switches.On("KARMAX_MEMORY_PACK") {
		return nil
	}
	out := append([]string(nil), e.Source.tags()...)
	for _, t := range append(e.Tags[:len(e.Tags):len(e.Tags)], out...) {
		// "pr:owner/name#12" and "branch:owner/name@fix" name their repository.
		kind, key, ok := strings.Cut(strings.ToLower(t), ":")
		if end := strings.IndexAny(key, "#@"); ok && (kind == "pr" || kind == "branch") && end > 0 && strings.Contains(key[:end], "/") {
			out = append(out, "repo:"+key[:end])
		}
	}
	if e.Pinned {
		out = append(out, TagPinned)
	}
	return out
}
