package builtin

import (
	"encoding/json"

	"github.com/MelloB1989/karmax/internal/memory"
	"github.com/MelloB1989/karmax/internal/tools"
)

// withRecord is memory.ingest's manifest with what a record of the fact says
// (KARMAX_MEMORY_FACTCHECK), all optional.
func withRecord(m tools.ToolManifest) tools.ToolManifest {
	var schema struct {
		Type       string                     `json:"type"`
		Properties map[string]json.RawMessage `json:"properties"`
		Required   []string                   `json:"required,omitempty"`
	}
	if json.Unmarshal(m.Parameters, &schema) != nil {
		return m
	}
	var howto struct {
		Description string   `json:"description"`
		Enum        []string `json:"enum"`
	}
	kinds, about := memory.RecordKinds(), "Optional: what kind of fact it is. rule: a standing rule; trait: how somebody is; profile: who they are; state: how a thing is now; event: a dated thing."
	if json.Unmarshal(schema.Properties["kind"], &howto) == nil && howto.Description != "" {
		kinds, about = append(kinds, memory.CategoryHowto), about+" "+howto.Description
	}
	for name, p := range map[string]map[string]any{
		"subject":      {"description": "Optional: who or what the fact is about, by name: a person's full name, a company, a project (owner/repo for a repository), or 'operator' for the operator."},
		"subject_type": {"description": "Optional: what the subject is.", "enum": memory.RecordTypes()},
		"kind":         {"description": about, "enum": kinds},
		"field":        {"description": "Optional: only when the fact gives the one current value of this for its subject.", "enum": memory.RecordFields},
	} {
		p["type"] = "string"
		schema.Properties[name], _ = json.Marshal(p)
	}
	raw, err := json.Marshal(schema)
	if err != nil {
		return m
	}
	m.Parameters = raw
	return m
}

// recordGiven is what the caller said of the fact's record.
func recordGiven(input map[string]any) memory.RecordHint {
	str := func(k string) string { s, _ := input[k].(string); return s }
	return memory.RecordOf(str("subject"), str("kind"), memory.RecordHints{SubjectType: str("subject_type"), Field: str("field")})
}
