package connectors

import (
	"testing"

	"github.com/MelloB1989/karmax/pkg/connectorkit"
)

func TestAConnectorsToolSaysWhetherItNotesItsReads(t *testing.T) {
	for _, notes := range []bool{true, false} {
		tool := &connectorTool{tool: connectorkit.Tool{Name: "x.post", NotesReads: notes}}
		if tool.Manifest().NotesReads != notes {
			t.Errorf("NotesReads %v is lost", notes)
		}
	}
}
