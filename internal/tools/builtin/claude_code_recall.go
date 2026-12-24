package builtin

import (
	"context"
	"strings"

	"github.com/MelloB1989/karmax/internal/memory"
)

const (
	recallHits = 8    // memories a task is given from each memory
	recallAsk  = 1000 // of its text that memory is searched with
)

// recall is what memory holds about a task, once memory goes by who asks. It is
// searched by meaning for the whole of what was asked, and in the memory of the
// person the run answers too. Its first four long words, searched one by one,
// miss most of what a store that ranks by meaning would find.
func (t *ClaudeCodeTool) recall(ctx context.Context, prompt string) []string {
	ask := strings.TrimSpace(strings.TrimPrefix(prompt, interruptedPrompt("")))
	if len(ask) > recallAsk {
		ask = strings.ToValidUTF8(ask[:recallAsk], "")
	}
	in := []*memory.Manager{t.MemoryMgr}
	if t.Scopes != nil {
		if own := t.Scopes.Own(ctx); own != nil {
			in = []*memory.Manager{own, t.MemoryMgr}
		}
	}
	seen := map[string]bool{}
	var hits []string
	for _, m := range in {
		found, _ := m.As(memory.AskerFrom(ctx)).Search(ctx, memory.Query{Text: ask, TopK: recallHits})
		for _, r := range found {
			if seen[r.Entry.Content] {
				continue
			}
			seen[r.Entry.Content] = true
			hits = append(hits, "- "+truncate(r.Entry.Content, 200))
		}
	}
	return hits
}
