package runtime

import (
	"context"
	"slices"
	"testing"

	"github.com/MelloB1989/karmax/internal/circle"
	"github.com/MelloB1989/karmax/internal/memory"
)

// The key of a chat's session names the chat, so a chat's turn is shown its own
// sessions alone, and a turn of nobody known only nobody's.
func TestAChatIsNotShownTheSessionsOfOthers(t *testing.T) {
	listed := func(rt *KarmaxRuntime, ctx context.Context) (keys []string) {
		t.Helper()
		res, err := (&harnessListTool{ref: &harnessRef{rt: rt}}).Execute(ctx, nil)
		if err != nil || res.IsError {
			t.Fatalf("%+v, %v", res, err)
		}
		for _, s := range res.Output.(map[string]any)["sessions"].([]map[string]any) {
			keys = append(keys, s["key"].(string))
		}
		slices.Sort(keys)
		return keys
	}
	one, two, nobody := chatTurnOf("1@g.us", "m1"), chatTurnOf("2@g.us", "m2"), context.Background()
	turns := []context.Context{operatorsTurn, one, two, nobody}
	for _, scopes := range []memory.Scoping{memory.ScopesOn, memory.ScopesCount, memory.ScopesOff} {
		rt, _ := rightsRig(t, scopes)
		for _, ctx := range turns {
			if err := waysIn(rt)["agent"].send(ctx, "hello"); err != nil {
				t.Fatal(err)
			}
		}
		all := liveUnder(rt, "agent:a")
		slices.Sort(all)
		for _, ctx := range turns {
			want := all
			if who := memory.AskerFrom(ctx); scopes == memory.ScopesOn && !who.Operator {
				want = []string{circle.SessionKeyFor("agent:a", who)}
			}
			if got := listed(rt, ctx); !slices.Equal(got, want) {
				t.Errorf("%v: %+v is shown %q, want %q", scopes, memory.AskerFrom(ctx), got, want)
			}
		}
	}
}
