package store

import (
	"path/filepath"
	"testing"

	"go.uber.org/zap"
)

// The guard refuses a tool when its beginning cannot be written down. It can
// only do so when it is told: a journal that cannot be read is not a turn
// without a row.
func TestAJournalThatCannotBeReadDoesNotLetAToolRunUnmarked(t *testing.T) {
	s, err := New(filepath.Join(t.TempDir(), "k.db"), zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.StartAgentTurn(AgentTurn{ID: "t", AgentID: "a", EventID: "e", Attempt: 1}); err != nil {
		t.Fatal(err)
	}
	s.Close()
	if err := s.MarkTurnActed("e", "billing.send"); err == nil {
		t.Error("nothing could be read or written, and MarkTurnActed says all is well: the tool runs unmarked")
	}
}
