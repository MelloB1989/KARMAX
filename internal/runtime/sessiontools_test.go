package runtime

import (
	"context"
	"strings"
	"testing"

	"github.com/MelloB1989/karmax/internal/circle"
	"github.com/MelloB1989/karmax/internal/memory"
	"github.com/MelloB1989/karmax/internal/tools"
	"github.com/MelloB1989/karmax/internal/toolscope"
)

// What a chat's turn gets of the tools that show a session, by the key of
// another chat's, of the operator's and of its own: in process and as a turn's
// grant (Refuse), and with the session's own token (RefuseCall). harness.list
// names every key, so a key is no secret.
func TestAChatIsNotToldOfAnothersSession(t *testing.T) {
	t.Cleanup(func() { toolscope.Set(toolscope.Rules{}) })
	one, two := chatTurnOf("1@g.us", "m1"), chatTurnOf("2@g.us", "m2")
	for _, scopes := range []memory.Scoping{memory.ScopesOn, memory.ScopesOff} {
		rt, _ := rightsRig(t, scopes)
		for _, ctx := range []context.Context{operatorsTurn, one, two} {
			if err := waysIn(rt)["agent"].send(ctx, "hello"); err != nil {
				t.Fatal(err)
			}
		}
		ref := &harnessRef{rt: rt}
		own, others := "agent:a", "agent:a"
		if scopes == memory.ScopesOn {
			own, others = circle.SessionKeyFor("agent:a", memory.AskerFrom(one)), circle.SessionKeyFor("agent:a", memory.AskerFrom(two))
		}
		for _, people := range []bool{true, false} {
			_, uncut := memoryRules(people, scopes)
			toolscope.Set(toolscope.Rules{People: people, Memory: uncut})
			ways := map[string]func(ctx context.Context, name string, in map[string]any) string{
				"in process": toolscope.Refuse,
				"token": func(ctx context.Context, name string, in map[string]any) string {
					return toolscope.RefuseCall(ctx, uncut && !memory.AskerFrom(ctx).Operator, name, in)
				},
			}
			for way, scope := range ways {
				refused := func(ctx context.Context, tool tools.Tool, key string) bool {
					t.Helper()
					in := map[string]any{"key": key}
					if scope(ctx, tool.Manifest().Name, in) != "" {
						return true
					}
					res, err := tool.Execute(ctx, in)
					if err != nil {
						t.Fatal(err)
					}
					return strings.Contains(res.Error, errNotYourSession.Error())
				}
				rule := people || scopes == memory.ScopesOn
				for _, tool := range []tools.Tool{&harnessShowTool{ref: ref}, &harnessTranscriptTool{ref: ref}} {
					for _, key := range []string{others, "agent:a", " " + others + " "} {
						if got := refused(one, tool, key); got != rule {
							t.Errorf("people %v, scopes %v, %s: %s of %q for another chat: refused %v, want %v", people, scopes, way, tool.Manifest().Name, key, got, rule)
						}
						if refused(operatorsTurn, tool, key) {
							t.Errorf("people %v, scopes %v, %s: %s of %q is refused to the operator", people, scopes, way, tool.Manifest().Name, key)
						}
					}
				}
				if got := scope(one, "sessions.consult", map[string]any{"question": "x"}) != ""; got != rule {
					t.Errorf("people %v, scopes %v, %s: sessions.consult refused %v, want %v", people, scopes, way, got, rule)
				}
				if !people && refused(one, &harnessShowTool{ref: ref}, own) {
					t.Errorf("scopes %v, %s: a chat is refused its own session", scopes, way)
				}
			}
		}
	}
}
