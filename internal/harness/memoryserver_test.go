package harness

import (
	"testing"

	"github.com/MelloB1989/karmax/internal/memory"
)

// Only KARMAX's own servers say themselves what they show: another server's
// recall may show anything.
func TestWhichToolsNoteTheirReads(t *testing.T) {
	s := &Session{MemoryServer: "my store"}
	for tool, want := range map[string]bool{
		"mcp__karmax__recall_memory": true, "mcp__my_store__recall_memory": true, "mcp__other__save_memory": true,
		"mcp__other__recall_memory": false, "mcp__my_store2__recall_memory": false, "Bash": false, "my_store__recall_memory": false,
	} {
		if got := s.notesItself(tool); got != want {
			t.Errorf("%s: %v, want %v", tool, got, want)
		}
		turn := new(memory.Turn)
		s.waiting, s.asked = true, memory.InTurn(t.Context(), turn)
		ev := event{Type: "assistant"}
		ev.Message.Content = []contentBlock{{Type: "tool_use", Name: tool}}
		s.noteReads(ev)
		from := memory.Source{Channel: "whatsapp", Conversation: "x", Audience: "x"}.AfterTurn(s.asked)
		if noted := from.Audience == memory.AudienceOperator; noted == want {
			t.Errorf("%s: noted %v", tool, noted)
		}
	}
	if (&Session{}).notesItself("mcp____recall_memory") {
		t.Error("a server without a name is taken for KARMAX's")
	}
}
