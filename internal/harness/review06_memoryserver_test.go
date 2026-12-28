package harness

import (
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/memory"
)

// With harness.memory_server KARMAX's own tools are named after that server. The
// session then takes a call of its own save_memory for a read of something
// unknown, and what a group's turn saves is never the group's.
func TestReview06KarmaxsToolsUnderTheRawServersName(t *testing.T) {
	audience := func(tool string) string {
		turn := new(memory.Turn)
		s := &Session{waiting: true, asked: memory.InTurn(t.Context(), turn)}
		ev := event{Type: "assistant"}
		ev.Message.Content = []contentBlock{{Type: "tool_use", Name: tool}}
		s.noteReads(ev)
		return memory.ChatSource("whatsapp", "main", "1@g.us", "dana", "m1", time.Now()).AfterTurn(s.asked).Audience
	}
	if own, named := audience("mcp__karmax__save_memory"), audience("mcp__store__save_memory"); own != named {
		t.Errorf("saved for %q under KARMAX's name and for %q under memory_server's", own, named)
	}
}
