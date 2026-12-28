package harness

import (
	"context"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/memory"
)

func TestTheCLIsOwnToolsCountAsReads(t *testing.T) {
	group := memory.ChatSource("whatsapp", "", "1@g.us", "u", "m", time.Now())
	for name, unsure := range map[string]bool{"Bash": true, "Read": true, "mcp__other__mail": true, "SomethingNew": true,
		"TodoWrite": false, "mcp__karmax__memory_ingest": false} {
		sup, _, _ := newBGSupervisor(t, `while IFS= read -r line; do
  echo '{"type":"assistant","message":{"model":"m","content":[{"type":"tool_use","id":"t1","name":"`+name+`","input":{}}]}}'
  `+resultOK+`
done
`)
		ctx := memory.InTurn(memory.WithSource(context.Background(), group), new(memory.Turn))
		if _, err := sup.Send(ctx, "agent:k", "agent", "hi"); err != nil {
			t.Fatal(err)
		}
		if s := group.AfterTurn(ctx); s.Unsure != unsure {
			t.Errorf("%s: %+v", name, s)
		}
	}
}
