package builtin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/MelloB1989/karmax/internal/memory"
	"github.com/MelloB1989/karmax/internal/tools"
)

// withHowto is memory.ingest's manifest with the kind "howto". Its content and
// category are no longer required by the schema, since a how-to has neither;
// Execute still asks a fact for them.
func withHowto(m tools.ToolManifest) tools.ToolManifest {
	var schema struct {
		Type       string                     `json:"type"`
		Properties map[string]json.RawMessage `json:"properties"`
	}
	if json.Unmarshal(m.Parameters, &schema) != nil {
		return m
	}
	for name, about := range map[string]string{
		"kind": "Set to 'howto' to save how something is done (how to deploy X, how to renew Y) instead of a fact. " +
			"It then needs name, when, steps and examples, and no content or category. Saving the same procedure again updates it.",
		"name":     "For a howto: what the procedure is called, telling it from similar ones (which system, which environment).",
		"when":     "For a howto: one sentence, when to use it.",
		"steps":    "For a howto: all its steps in order, one a line, with exact commands; one clear step is enough. Never a password, key or token.",
		"examples": "For a howto: three requests it answers, one a line, each in different words.",
	} {
		p := map[string]any{"type": "string", "description": about}
		if name == "kind" {
			p["enum"] = []string{"fact", memory.CategoryHowto}
		}
		schema.Properties[name], _ = json.Marshal(p)
	}
	raw, err := json.Marshal(schema)
	if err != nil {
		return m
	}
	m.Parameters = raw
	m.Description += " To save HOW something is done, set kind to 'howto'."
	return m
}

// howto saves a procedure in the one document it has.
func (t *MemoryIngestTool) howto(ctx context.Context, input map[string]any) (tools.ToolResult, error) {
	str := func(k string) string { s, _ := input[k].(string); return s }
	h := memory.Howto{Name: str("name"), When: str("when"), Steps: memory.HowtoItems(input["steps"]), Examples: memory.HowtoItems(input["examples"])}
	if len(h.Steps) == 0 {
		h.Steps = memory.HowtoItems(input["content"]) // told as a fact is
	}

	mgr, _ := t.managerFor(ctx, input)
	if mgr == nil {
		mgr = t.MemoryMgr
	}
	src, about, err := t.given(ctx, input)
	if err != nil {
		return tools.ErrorResult(err), nil
	}
	var tags []string
	for _, tag := range append(strings.Split(str("tags"), ","), memory.PersonTag(src.Person), memory.ChatTag(src.Chat)) {
		if tag = strings.TrimSpace(tag); tag != "" {
			tags = append(tags, tag)
		}
	}
	importance := str("importance")
	if importance == "" {
		importance = "medium"
	}
	saved, err := mgr.SaveHowto(ctx, h, memory.MemoryEntry{AgentID: t.AgentID, Role: "system", Tags: tags,
		Importance: importanceToInt(importance), OccurredAt: about.At, DayOnly: about.Day, Source: src})
	var refused *memory.HowtoError
	switch {
	case errors.As(err, &refused):
		return tools.ErrorResult(refused), nil
	case err != nil:
		return tools.ErrorResult(fmt.Errorf("failed to save the how-to: %w", err)), nil
	}
	switch saved.State {
	case memory.SaveSame:
		return tools.SuccessResult(fmt.Sprintf("Memory already has this how-to (%s). Nothing was changed.", saved.Of)), nil
	case memory.SaveReplaced:
		return tools.SuccessResult(fmt.Sprintf("How-to updated (%s): the steps that changed carry the date.", saved.Of)), nil
	}
	return tools.SuccessResult(fmt.Sprintf("How-to %s: %s", saved.State, h.Name)), nil
}
