package toolscope

import (
	"encoding/json"
	"testing"

	"github.com/MelloB1989/karmax/internal/tools"
)

func TestIngestWithReplacesIsStillOffered(t *testing.T) {
	m := tools.ToolManifest{Name: "memory.ingest", Parameters: json.RawMessage(`{"properties":{"content":{},"category":{},"replaces":{}},"required":["content","category"]}`)}
	if !bound(m) {
		t.Error("memory.ingest is not offered any more to anybody but the operator: replaces is not in binds")
	}
}

func TestIngestWithARecordIsStillOffered(t *testing.T) {
	m := tools.ToolManifest{Name: "memory.ingest", Parameters: json.RawMessage(`{"properties":{"content":{},"category":{},"subject":{},"subject_type":{},"kind":{},"field":{}},"required":["content","category"]}`)}
	if !bound(m) {
		t.Error("memory.ingest is not offered any more to anybody but the operator: its record parameters are not in binds")
	}
}
