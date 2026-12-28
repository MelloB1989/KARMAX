package builtin

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/memory"
	"github.com/MelloB1989/karmax/internal/tools"
)

// comms.send tells the model what was last sent to the same chat, whichever turn
// sent it. A group's turn that writes to a direct chat is so shown what another
// turn said there, and the tool says that it notes its reads itself.
func TestReview19ASendThatQuotesADirectChatIsNotedForTheTurn(t *testing.T) {
	tool := &CommsSendTool{SendFunc: func(string, string, string) error { return nil }}
	send := func(ctx context.Context, text string) tools.ToolResult {
		t.Helper()
		res, err := tools.Run(ctx, tool, map[string]any{"channel_id": "wa", "target": "1555@s.whatsapp.net", "content": text})
		if err != nil || res.IsError {
			t.Fatalf("%+v %v", res, err)
		}
		return res
	}
	dm := memory.ChatSource("whatsapp", "wa", "1555@s.whatsapp.net", "1555", "m", time.Now())
	send(memory.InTurn(memory.WithSource(context.Background(), dm), new(memory.Turn)), "Your salary will be 90k.")

	group := memory.ChatSource("whatsapp", "wa", "1@g.us", "u", "m", time.Now())
	ctx := memory.InTurn(memory.WithSource(context.Background(), group), new(memory.Turn))
	res := send(ctx, "The group says hello.")
	out, _ := res.Output.(map[string]any)
	if was, _ := out["previous_message"].(string); !strings.Contains(was, "90k") {
		t.Fatalf("nothing private was shown: %+v", res)
	}
	if s := group.AfterTurn(ctx); !s.Apart && !s.Unsure {
		t.Errorf("the turn was shown %q and its note is still the group's own: %+v", out["previous_message"], s)
	}
}
