package builtin

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/MelloB1989/karmax/internal/memory"
	"github.com/MelloB1989/karmax/internal/policy"
	"github.com/MelloB1989/karmax/internal/store"
	"go.uber.org/zap"
)

func TestASessionWithdrawsItsOwnRequestOnly(t *testing.T) {
	s, err := store.New(filepath.Join(t.TempDir(), "k.db"), zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	p := policy.Default()
	tool := &ProposeTool{Store: s, Policy: &p}
	mine := memory.WithSource(context.Background(), memory.Source{Channel: "whatsapp", Conversation: "a"})
	other := memory.WithSource(context.Background(), memory.Source{Channel: "whatsapp", Conversation: "b"})
	res, _ := tool.Execute(mine, map[string]any{"title": "Pay", "action": "pay 5", "floor": "payments"})
	id, _ := res.Output.(map[string]any)["proposal_id"].(string)
	if id == "" {
		t.Fatalf("%+v", res)
	}
	for name, ctx := range map[string]context.Context{"another conversation": other, "none": context.Background()} {
		if res, _ := tool.Execute(ctx, map[string]any{"withdraw": id}); !res.IsError {
			t.Errorf("%s withdrew it", name)
		}
	}
	if res, _ := tool.Execute(mine, map[string]any{"withdraw": id}); res.IsError {
		t.Error(res.Error)
	}
	if q, _ := s.GetProposal(id); q.Status != "withdrawn" {
		t.Error(q.Status)
	}
	if res, _ := tool.Execute(mine, map[string]any{"withdraw": id}); !res.IsError {
		t.Error("it was withdrawn twice")
	}
}
