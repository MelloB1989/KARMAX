package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/MelloB1989/karmax/internal/memory"
	"github.com/MelloB1989/karmax/internal/tools"
)

// memory.retrieve is a direct search unless the caller asks for more. An
// agent searching memory for every question cost a model session and many
// seconds each time; most questions are answered by the dated memories a
// plain search returns in about one. The agentic path is the caller's choice,
// per call.

// recallStore is one memory as memory.retrieve reads it.
type recallStore interface {
	Search(ctx context.Context, q memory.Query) ([]memory.SearchResult, error)
	Ask(ctx context.Context, query string, topK int) (memory.Answered, error)
}

// recallIn is a memory this turn may read, and whose it is.
type recallIn struct {
	store recallStore
	label string
}

type memoryRetrieveTool struct {
	read func(ctx context.Context) []recallIn
	// retriever is KARMAX's own retrieval sub-agent: the agentic path for a
	// question the store's agent cannot take (a time range, two memories, a
	// store with no agent), and when that agent fails.
	retriever func(ctx context.Context, query string) (string, error)
}

func (t *memoryRetrieveTool) Manifest() tools.ToolManifest {
	return tools.ToolManifest{
		Name: "memory.retrieve", StartsNothing: true, NotesReads: true,
		ReadOnly: true,
		Description: "Search long-term memory: past conversations, decisions, facts, people and project context. " +
			"By default this is a direct search: about a second, no model, and it returns the matching memories with their dates. Use it that way for almost everything, and search again with other words if the first try is thin. " +
			"Set agentic=true only when one search cannot answer the question, because it needs several searches joined or a judgement across many memories: a model then searches memory in steps and writes an answer with the memories it rests on. That takes several seconds up to half a minute and is paid for per call.",
		Parameters: json.RawMessage(`{
			"type": "object",
			"properties": {
				"query": {"type": "string", "description": "What to look for, or with agentic=true the question to answer"},
				"agentic": {"type": "boolean", "description": "Default false: a direct search. True: a model searches memory in several steps and answers; slower and paid for, so only for a question one search cannot answer."},
				"limit": {"type": "integer", "description": "How many memories to return. Default 8."},
				"since": {"type": "string", "description": "Optional: only things that happened on or after this date (2026-03-02) or RFC 3339 time."},
				"until": {"type": "string", "description": "Optional: only things that happened on or before this date or RFC 3339 time."}
			},
			"required": ["query"]
		}`),
	}
}

// truthy reads a flag that arrives as a boolean or as a word.
func truthy(v any) bool {
	switch b := v.(type) {
	case bool:
		return b
	case string:
		switch strings.ToLower(strings.TrimSpace(b)) {
		case "true", "yes", "1", "on":
			return true
		}
	}
	return false
}

func (t *memoryRetrieveTool) Execute(ctx context.Context, input map[string]any) (tools.ToolResult, error) {
	query := strings.TrimSpace(strOr(input["query"], ""))
	if query == "" {
		return tools.ErrorResult(fmt.Errorf("query is required")), nil
	}
	limit := intOr(input["limit"], 8)
	if limit <= 0 {
		limit = 8
	}
	loc := memory.OperatorLocation()
	w := memory.WindowFrom(ctx)
	if v, ok := memory.ParseWhen(strOr(input["since"], ""), loc, false); ok {
		w.Since = v
	}
	if v, ok := memory.ParseWhen(strOr(input["until"], ""), loc, true); ok {
		w.Until = v
	}
	ranged := !w.Since.IsZero() || !w.Until.IsZero()
	// One call is one read: the limit on lines of state now is for all the
	// memories it searches together (KARMAX_MEMORY_LIVE).
	ctx = memory.WithLiveRead(ctx)
	stores := t.read(ctx)

	out := map[string]any{"mode": "search"}
	// The agentic path is a model with tools of its own, so it is the operator's.
	if truthy(input["agentic"]) && !colleague(ctx) {
		answer, err := t.answer(ctx, stores, query, limit, w, ranged, loc)
		if err == nil {
			return tools.SuccessResult(answer), nil
		}
		out["note"] = "The agentic search failed (" + err.Error() + "); these are a direct search's results."
	}

	opts := memory.SearchOpts{Since: w.Since, Until: w.Until}
	var b strings.Builder
	var found int
	var firstErr error
	for _, in := range stores {
		res, err := in.store.Search(ctx, memory.Query{Text: query, TopK: limit, SearchOpts: opts})
		if err != nil {
			// One memory failing must not hide the other.
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		found += writeHits(&b, res, in.label, found)
	}
	if found == 0 && firstErr != nil {
		return tools.ErrorResult(fmt.Errorf("memory retrieval failed: %w", firstErr)), nil
	}
	if found == 0 {
		out["results"] = "no matching memories"
		return tools.SuccessResult(out), nil
	}
	out["results"] = strings.TrimSpace(b.String())
	return tools.SuccessResult(out), nil
}

// answer is the agentic path. The store's own agent takes one memory and no
// time range, so anything else goes to KARMAX's retriever, which honours both.
func (t *memoryRetrieveTool) answer(ctx context.Context, stores []recallIn, query string, limit int,
	w memory.Window, ranged bool, loc *time.Location) (map[string]any, error) {
	var storeErr error
	if !ranged && len(stores) == 1 {
		a, err := stores[0].store.Ask(ctx, query, limit)
		if err == nil {
			var b strings.Builder
			writeHits(&b, a.Sources, stores[0].label, 0)
			// "results" is the field callers have always read; here it is the answer.
			return map[string]any{"mode": "agentic", "results": a.Answer, "answer": a.Answer, "searches": a.Steps,
				"sources": strings.TrimSpace(b.String())}, nil
		}
		if ctx.Err() != nil {
			return nil, err
		}
		storeErr = err
	}
	if t.retriever == nil {
		if storeErr != nil {
			return nil, storeErr
		}
		return nil, errors.New("no agent can take this question")
	}
	if ranged {
		// The range rides the context to the retriever's searches and is said in the question.
		ctx = memory.WithWindow(ctx, w)
		query += "\n\n(Only memories about events"
		if !w.Since.IsZero() {
			query += " since " + w.Since.In(loc).Format(time.RFC3339)
		}
		if !w.Until.IsZero() {
			query += " until " + w.Until.In(loc).Format(time.RFC3339)
		}
		query += ".)"
	}
	text, err := t.retriever(ctx, query)
	if err != nil {
		return nil, err
	}
	return map[string]any{"mode": "agentic", "results": text, "answer": text}, nil
}

// writeHits lists memories with whose they are and their dates: when the
// thing happened, and when it was written down. Returns how many it wrote.
func writeHits(b *strings.Builder, res []memory.SearchResult, label string, from int) int {
	for i, r := range res {
		fmt.Fprintf(b, "[%d] %s (%s", from+i+1, r.Entry.ID, label)
		if at := r.Entry.OccurredAt; !at.IsZero() {
			fmt.Fprintf(b, ", happened %s", at.In(memory.OperatorLocation()).Format("2006-01-02"))
		}
		fmt.Fprintf(b, ", stored %s)\n%s\n\n", humanAge(r.Entry.CreatedAt), strings.TrimSpace(r.Entry.Content))
	}
	return len(res)
}
