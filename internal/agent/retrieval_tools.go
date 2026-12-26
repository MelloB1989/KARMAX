package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/MelloB1989/karmax/internal/memory"
	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/internal/tools"
)

// These tools are given to the memory-retrieval sub-agent (see memorymodel.go).
// They let it query the memory database, the page-index tree, the cold chat
// summaries, and the operator profile, so it can assemble accurate context for
// the main orchestration agent across multiple autonomous queries.

func intOr(v any, def int) int {
	switch n := v.(type) {
	case float64:
		return int(n)
	case int:
		return n
	}
	return def
}

func strOr(v any, def string) string {
	if s, ok := v.(string); ok {
		return s
	}
	return def
}

func oneLine(s string, max int) string {
	s = strings.TrimSpace(strings.ReplaceAll(s, "\n", " "))
	if len(s) > max {
		s = s[:max] + "…"
	}
	return s
}

// memSearchTool — semantic keyword search over long-term memory entries.
//
// Searches BOTH tiers when helping somebody: the organisation's memory and
// theirs. Results say which, because "the team decided X" and "you told me X"
// carry different weight and the agent has to be able to tell them apart.
type memSearchTool struct {
	mem    *memory.Manager
	scopes *memory.Scopes
}

// searchIn is the set of memories one query should cover.
func (t *memSearchTool) searchIn(ctx context.Context) []*memory.Manager {
	if t.scopes == nil {
		return []*memory.Manager{t.mem}
	}
	return t.scopes.Read(ctx)
}

func (t *memSearchTool) Manifest() tools.ToolManifest {
	return tools.ToolManifest{
		Name: "mem_search", StartsNothing: true,
		Description: "Semantic search over the operator's long-term memory (facts, decisions, projects, people, tasks, preferences). " +
			"Run several focused queries with different keywords to be thorough.",
		Parameters: json.RawMessage(`{"type":"object","properties":{"query":{"type":"string"},"limit":{"type":"integer","description":"default 12"},"since":{"type":"string","description":"Only memories whose subject happened on or after this date or RFC 3339 time."},"until":{"type":"string","description":"Only memories whose subject happened on or before this date or RFC 3339 time."},"chat":{"type":"string","description":"Only memories learned in this chat id."},"person":{"type":"string","description":"Only memories learned from this person id."}},"required":["query"]}`),
	}
}

// opts reads the narrowing arguments, defaulting to the turn's window.
func (t *memSearchTool) opts(ctx context.Context, in map[string]any) memory.SearchOpts {
	loc := memory.OperatorLocation()
	w := memory.WindowFrom(ctx)
	if v, ok := memory.ParseWhen(strOr(in["since"], ""), loc, false); ok {
		w.Since = v
	}
	if v, ok := memory.ParseWhen(strOr(in["until"], ""), loc, true); ok {
		w.Until = v
	}
	o := memory.SearchOpts{Since: w.Since, Until: w.Until}
	if tag := memory.ChatTag(strOr(in["chat"], "")); tag != "" {
		o.TagsAll = append(o.TagsAll, tag)
	}
	if tag := memory.PersonTag(strOr(in["person"], "")); tag != "" {
		o.TagsAll = append(o.TagsAll, tag)
	}
	return o
}

func (t *memSearchTool) Execute(ctx context.Context, in map[string]any) (tools.ToolResult, error) {
	q, _ := in["query"].(string)
	limit := intOr(in["limit"], 12)
	opts := t.opts(ctx, in)
	ctx = memory.WithLiveRead(ctx) // one read across the tiers (KARMAX_MEMORY_LIVE)

	managers := t.searchIn(ctx)
	var sb strings.Builder
	var found int
	var firstErr error
	wide := memory.SearchWideFromEnv()
	longer := 0 // how much longer than without wide the answer is so far

	for _, m := range managers {
		reader := m.As(memory.AskerFrom(ctx))
		res, err := reader.Search(ctx, memory.Query{Text: q, TopK: limit, SearchOpts: opts})
		if err != nil {
			// One tier failing must not hide the other. A member namespace that
			// has never been written to is the ordinary case, not an error
			// worth abandoning the whole search for.
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		for _, r := range res {
			found++
			short := func(s string) string { return oneLine(s, searchChars) }
			shown, whole := memory.CutBesideLive(r.Entry.Content, short), ""
			if wide {
				was := len(shown)
				shown, whole = t.wide(reader, m, r, q, found)
				if longer += len(shown) - was; longer+len(whole) > searchWideMore {
					whole = ""
				}
				longer += len(whole)
			}
			sb.WriteString(fmt.Sprintf("- [%s | stored %s] (%.0f%%) %s%s\n",
				scopeLabel(t.scopes, m), humanAge(r.Entry.CreatedAt), r.Score*100,
				shown, whole))
		}
	}

	if found == 0 {
		if firstErr != nil {
			return tools.ErrorResult(firstErr), nil
		}
		return tools.SuccessResult("no matching memory entries"), nil
	}
	return tools.SuccessResult(sb.String()), nil
}

const (
	searchChars     = 260 // of one result
	searchWideChars = 900 // of each of the first searchWideFirst
	searchWideFirst = 3
	searchWideMore  = 2500 // the most a whole answer may grow by
)

// wide is what KARMAX_MEMORY_SEARCH_WIDE shows of the nth result, and for one
// that is cut the line that says how to read it whole, if a tool can.
func (t *memSearchTool) wide(reader memory.Reader, m *memory.Manager, r memory.SearchResult, q string, nth int) (shown, whole string) {
	most, cut := searchChars, false
	if nth <= searchWideFirst {
		most = searchWideChars
	}
	shown = memory.CutBesideLive(r.Entry.Content, func(s string) (out string) {
		out, cut = memory.ShownFor(r.Entry.ID, s, q, most)
		return out
	})
	// tree_navigate reads the local index of one memory, which holds no file of
	// GitLoom.
	if cut && m == t.mem && r.Entry.ID != "" {
		if n, ok, err := reader.Node(r.Entry.ID); err == nil && ok && len(n.SearchText) >= len(r.Entry.Content) {
			whole = fmt.Sprintf("\n  (cut; whole: tree_navigate node_id=%q)", r.Entry.ID)
		}
	}
	return shown, whole
}

// scopeLabel says which tier a result came from, in words the model can act on.
func scopeLabel(sc *memory.Scopes, m *memory.Manager) string {
	if sc == nil || m.Namespace() == sc.GlobalNamespace() {
		return "org"
	}
	return "this person"
}

// humanAge renders how long ago t was, so the agent can reason about staleness
// (a "deadline Friday" stored 3 weeks ago is almost certainly resolved/missed).
func humanAge(t time.Time) string {
	if t.IsZero() {
		return "unknown"
	}
	d := time.Since(t)
	switch {
	case d < 36*time.Hour:
		if d < 18*time.Hour {
			return "today"
		}
		return "yesterday"
	case d < 7*24*time.Hour:
		return fmt.Sprintf("%d days ago", int(d.Hours()/24))
	case d < 60*24*time.Hour:
		return fmt.Sprintf("%d weeks ago", int(d.Hours()/(24*7)))
	case d < 365*24*time.Hour:
		return fmt.Sprintf("%d months ago", int(d.Hours()/(24*30)))
	default:
		return fmt.Sprintf("%d+ months ago", int(d.Hours()/(24*30)))
	}
}

// memRecentTool — the freshest memory entries (latest hot context).
type memRecentTool struct{ mem *memory.Manager }

func (t *memRecentTool) Manifest() tools.ToolManifest {
	return tools.ToolManifest{
		Name: "mem_recent", StartsNothing: true,
		Description: "Return the most recently stored memory entries — the freshest 'hot' context about what's currently going on.",
		Parameters:  json.RawMessage(`{"type":"object","properties":{"limit":{"type":"integer","description":"default 15"}}}`),
	}
}

func (t *memRecentTool) Execute(ctx context.Context, in map[string]any) (tools.ToolResult, error) {
	entries, err := t.mem.As(memory.AskerFrom(ctx)).Recent(ctx, intOr(in["limit"], 15))
	if err != nil {
		return tools.ErrorResult(err), nil
	}
	if len(entries) == 0 {
		return tools.SuccessResult("no memory entries yet"), nil
	}
	var sb strings.Builder
	for _, e := range entries {
		sb.WriteString(fmt.Sprintf("- [stored %s] %s\n", humanAge(e.CreatedAt), oneLine(memory.WithAsOf(e, 240), 240)))
	}
	return tools.SuccessResult(sb.String()), nil
}

// pageIndexTool — search the structured page-index tree of memory.
type pageIndexTool struct{ mem *memory.Manager }

func (t *pageIndexTool) Manifest() tools.ToolManifest {
	return tools.ToolManifest{
		Name: "tree_search", StartsNothing: true,
		Description: "Search the page-index tree (the structured/categorized index of memory) for matching nodes and their summaries.",
		Parameters:  json.RawMessage(`{"type":"object","properties":{"query":{"type":"string"},"limit":{"type":"integer","description":"default 10"}},"required":["query"]}`),
	}
}

func (t *pageIndexTool) Execute(ctx context.Context, in map[string]any) (tools.ToolResult, error) {
	q, _ := in["query"].(string)
	nodes, err := t.mem.As(memory.AskerFrom(ctx)).Nodes(q, intOr(in["limit"], 10))
	if err != nil {
		return tools.ErrorResult(err), nil
	}
	if len(nodes) == 0 {
		return tools.SuccessResult("no matching tree nodes"), nil
	}
	var sb strings.Builder
	for _, n := range nodes {
		s := n.Summary
		if s == "" {
			s = n.SearchText
		}
		sb.WriteString(fmt.Sprintf("- %s: %s\n", n.Title, oneLine(s, 220)))
	}
	return tools.SuccessResult(sb.String()), nil
}

// treeNavigateTool implements PageIndex-style TREE TRAVERSAL: the retrieval
// sub-agent walks the memory tree one level at a time (root → category → memory
// leaf), reading summaries at each level and drilling into the relevant branch,
// instead of relying only on flat keyword search. This is precise when the
// topic maps to a category (project/relationship/task/decision/…).
type treeNavigateTool struct{ mem *memory.Manager }

func (t *treeNavigateTool) Manifest() tools.ToolManifest {
	return tools.ToolManifest{
		Name: "tree_navigate", StartsNothing: true,
		Description: "Traverse the memory TREE one level at a time to reach a specific memory. " +
			"Call with node_id empty or 'root' to see the top-level categories (with how many memories each holds). " +
			"Call with a category node_id (e.g. 'cat:project') to list the memories under it. " +
			"Call with a memory node_id to read that memory in full. " +
			"Prefer this to drill down by topic/category; use mem_search for keyword lookups.",
		Parameters: json.RawMessage(`{"type":"object","properties":{"node_id":{"type":"string","description":"Node to open: empty/'root' for top categories; 'cat:<category>' for that category's memories; a memory id to read it fully."}}}`),
	}
}

func (t *treeNavigateTool) Execute(ctx context.Context, in map[string]any) (tools.ToolResult, error) {
	nodeID := strings.TrimSpace(strOr(in["node_id"], ""))
	index := t.mem.As(memory.AskerFrom(ctx))

	// Root: list the top-level categories.
	if nodeID == "" || strings.EqualFold(nodeID, "root") {
		cats, err := index.NodesUnder("root")
		if err != nil {
			return tools.ErrorResult(err), nil
		}
		if len(cats) == 0 {
			return tools.SuccessResult("the memory tree is empty"), nil
		}
		var sb strings.Builder
		sb.WriteString("Memory tree — top-level categories. Open one with tree_navigate(node_id=…):\n")
		for _, c := range cats {
			sb.WriteString(fmt.Sprintf("- [%s] %s\n", c.NodeID, c.Title))
		}
		return tools.SuccessResult(sb.String()), nil
	}

	// Non-root: does it have children? If so it's an internal (category) node.
	children, err := index.NodesUnder(nodeID)
	if err != nil {
		return tools.ErrorResult(err), nil
	}
	if len(children) > 0 {
		var sb strings.Builder
		sb.WriteString(fmt.Sprintf("Memories under %s. Open one with tree_navigate(node_id=<id>):\n", nodeID))
		for _, c := range children {
			sb.WriteString(fmt.Sprintf("- [%s] %s\n", c.NodeID, oneLine(c.Title, 90)))
		}
		return tools.SuccessResult(sb.String()), nil
	}

	// Leaf (or unknown): return the node's full content.
	node, found, err := index.Node(nodeID)
	if err != nil {
		return tools.ErrorResult(err), nil
	}
	if !found {
		return tools.SuccessResult(fmt.Sprintf("no tree node with id %q (call tree_navigate with no node_id to start from the categories)", nodeID)), nil
	}
	content := node.SearchText
	if strings.TrimSpace(content) == "" {
		content = node.Summary
	}
	return tools.SuccessResult(fmt.Sprintf("%s\n\n%s", node.Title, strings.TrimSpace(content))), nil
}

// chatSummaryTool — search the cold per-chat background summaries.
type chatSummaryTool struct{ store *store.Store }

func (t *chatSummaryTool) Manifest() tools.ToolManifest {
	return tools.ToolManifest{
		Name:        "chat_summaries",
		Description: "Search the background ('cold') summaries of older WhatsApp conversations — useful for context about people the operator spoke to weeks or months ago.",
		Parameters:  json.RawMessage(`{"type":"object","properties":{"query":{"type":"string"},"limit":{"type":"integer","description":"default 8"}},"required":["query"]}`),
	}
}

func (t *chatSummaryTool) Execute(_ context.Context, in map[string]any) (tools.ToolResult, error) {
	q, _ := in["query"].(string)
	sums, err := t.store.SearchChatSummaries(q, intOr(in["limit"], 8))
	if err != nil {
		return tools.ErrorResult(err), nil
	}
	if len(sums) == 0 {
		return tools.SuccessResult("no matching chat summaries"), nil
	}
	var sb strings.Builder
	for _, c := range sums {
		sb.WriteString(fmt.Sprintf("### %s\n%s\n\n", c.ChatName, oneLine(c.Summary, 600)))
	}
	return tools.SuccessResult(sb.String()), nil
}

// profileReadTool — read the curated ABOUT_ME operator profile.
type profileReadTool struct{ mem *memory.Manager }

func (t *profileReadTool) Manifest() tools.ToolManifest {
	return tools.ToolManifest{
		Name:        "profile_read",
		Description: "Read the curated ABOUT_ME profile (the authoritative document about the operator: identity, projects, preferences, relationships, goals).",
		Parameters:  json.RawMessage(`{"type":"object","properties":{}}`),
	}
}

func (t *profileReadTool) Execute(_ context.Context, _ map[string]any) (tools.ToolResult, error) {
	p, err := t.mem.ReadProfile()
	if err != nil {
		return tools.ErrorResult(err), nil
	}
	if strings.TrimSpace(p) == "" {
		return tools.SuccessResult("profile is empty"), nil
	}
	return tools.SuccessResult(p), nil
}
