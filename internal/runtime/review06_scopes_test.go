package runtime

import (
	"testing"

	"github.com/MelloB1989/karmax/internal/memory"
	"go.uber.org/zap"
)

// A WhatsApp chat is listed as the operator's, but nothing signs its messages,
// so none is taken for the operator's (operatorNotices): no operator is known.
func TestReview06ScopesWithAnOperatorNobodyCanBe(t *testing.T) {
	t.Setenv("WHATSAPP_WEBHOOK_SECRET", "")
	rt := sessionRuntime(t)
	rt.memory.UseScopes(memory.ScopesOn)
	holdScopes(rt.memory, []operatorChannel{{channel: "wa", kind: "whatsapp", chats: []string{"15550100"}}}, rt.people, zap.NewNop())
	if rt.memory.Scopes() == memory.ScopesOn {
		t.Error("the rule is in force and would cut everybody")
	}
}
