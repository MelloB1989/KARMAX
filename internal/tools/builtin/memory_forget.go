package builtin

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/MelloB1989/karmax/internal/memory"
	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/internal/tools"
)

// MemoryForgetTool lets the agent curate its own long-term memory by removing a
// fact that is wrong, outdated, or superseded — making memory self-correcting
// rather than append-only.
type MemoryForgetTool struct {
	Store     *store.Store
	MemoryMgr *memory.Manager
	AgentID   string
}

func (t *MemoryForgetTool) Manifest() tools.ToolManifest {
	return tools.ToolManifest{
		Name: "memory.forget", StartsNothing: true, NotesReads: true,
		Description: "Remove a long-term memory that is wrong, outdated, or superseded, so your memory stays accurate. Pass 'id' to delete a specific entry, or 'query' to find and remove the best-matching memory (other close matches are listed, not deleted). When correcting a fact, forget the stale one and memory.ingest the corrected version.",
		Parameters: json.RawMessage(`{
			"type": "object",
			"properties": {
				"id": {"type": "string", "description": "Exact memory entry id to delete (most precise)."},
				"query": {"type": "string", "description": "Text describing the memory to remove; the single best match is deleted."}
			}
		}`),
	}
}

func (t *MemoryForgetTool) Execute(ctx context.Context, input map[string]any) (tools.ToolResult, error) {
	id, _ := input["id"].(string)
	query, _ := input["query"].(string)
	id = strings.TrimSpace(id)
	query = strings.TrimSpace(query)

	// Through the manager, not the store: a memory lives in the local cache and
	// in GitLoom, and deleting from one leaves the other to return it at the
	// next query.
	if id != "" {
		if !t.MemoryMgr.HoldsHowto(id) {
			if sees, err := t.MemoryMgr.As(memory.AskerFrom(ctx)).Sees(ctx, id); err != nil {
				return tools.ErrorResult(fmt.Errorf("could not read memory %s, so nothing was forgotten: %w", id, err)), nil
			} else if !sees {
				return tools.SuccessResult(fmt.Sprintf("Nothing was forgotten: there is no memory %s that you can see.", id)), nil
			}
		}
		if err := t.forgetOne(ctx, id); err != nil {
			return tools.ErrorResult(err), nil
		}
		return tools.SuccessResult(fmt.Sprintf("Forgot memory %s.", id)), nil
	}

	if query == "" {
		return tools.ErrorResult(fmt.Errorf("provide 'id' or 'query'")), nil
	}

	who := memory.AskerFrom(ctx)
	found, err := t.MemoryMgr.Recall(ctx, memory.Query{Text: query, TopK: 5}, who)
	if err != nil {
		return tools.ErrorResult(fmt.Errorf("search: %w", err)), nil
	}
	results := found.Results

	// Pageindex nodes (role "memory") are a derived index with no deletable
	// identity. Local rows and GitLoom hits both have one — a row id and a repo
	// path respectively, and Forget takes either.
	var top *memory.SearchResult
	var others, howtos []string
	for i := range results {
		r := results[i]
		if r.Entry.ID == "" || r.Entry.Role == "memory" {
			continue
		}
		if memory.IsHowto(r.Entry) {
			// Only one asked for by its name goes: a search that was about
			// something else must not take the way a thing is done with it.
			if who.Operator && t.MemoryMgr.HowtoNamed(ctx, r.Entry.ID, query) {
				top, others = &r, nil
				break
			}
			howtos = append(howtos, r.Entry.ID)
			continue
		}
		if top == nil {
			r := r
			top = &r
			continue
		}
		others = append(others, fmt.Sprintf("%s — %s", r.Entry.ID, truncateStr(stripTagPrefix(r.Entry.Content), 70)))
	}
	if top == nil && found.Notice() != "" {
		return tools.ErrorResult(fmt.Errorf("nothing was forgotten. %s", found.Notice())), nil
	}
	if top == nil {
		if len(howtos) > 0 {
			return tools.SuccessResult("Nothing was forgotten. Only how-tos match, and one is forgotten by its id or its exact name: " + strings.Join(howtos, "; ")), nil
		}
		return tools.SuccessResult("No matching memory found to forget."), nil
	}
	if err := t.forgetOne(memory.WithShown(ctx, top.Entry.Content), top.Entry.ID); err != nil {
		return tools.ErrorResult(err), nil
	}
	msg := fmt.Sprintf("Forgot: %q (id %s).", truncateStr(stripTagPrefix(top.Entry.Content), 100), top.Entry.ID)
	if n := found.Notice(); n != "" {
		msg += " " + n
	}
	if len(others) > 0 {
		msg += " Other close matches were NOT deleted (pass their id to forget too): " + strings.Join(others, "; ")
	}
	return tools.SuccessResult(msg), nil
}

// forgetOne removes ONE fact. A handle naming a document of several facts is
// refused rather than deleted: a document is everything known about a subject,
// and retiring one wrong fact must not take the rest with it.
func (t *MemoryForgetTool) forgetOne(ctx context.Context, id string) error {
	if t.MemoryMgr.HoldsHowto(id) && !memory.SourceFrom(ctx).Operator {
		return fmt.Errorf("%s is a how-to, which only the operator may have forgotten", id)
	}
	if may, err := t.MemoryMgr.MayTakeAway(ctx, id); err != nil {
		return fmt.Errorf("could not tell where memory %s is from, so nothing was forgotten: %w", id, err)
	} else if !may {
		return fmt.Errorf("nothing was forgotten: %s was not said in this chat alone, so only the operator may have it forgotten", id)
	}
	removed, err := t.MemoryMgr.ForgetFact(ctx, id)
	if err != nil {
		return fmt.Errorf("delete memory %s: %w", id, err)
	}
	if !removed {
		return fmt.Errorf("%s holds several facts; forget the one that is wrong by its section id (%s#<section>, as memory.retrieve shows it), or use memory.correct", id, id)
	}
	return nil
}

// stripTagPrefix removes leading "[category][importance]" tags for display.
func stripTagPrefix(s string) string {
	s = strings.TrimSpace(s)
	for strings.HasPrefix(s, "[") {
		i := strings.Index(s, "]")
		if i < 0 {
			break
		}
		s = strings.TrimSpace(s[i+1:])
	}
	return s
}
