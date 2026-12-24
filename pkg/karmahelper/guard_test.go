package karmahelper

import (
	"context"
	"errors"
	"testing"

	"github.com/MelloB1989/karmax/internal/tools"
)

// A tool the turn's guard refuses does not run, whichever way it is called.
func TestAGuardedTurnRunsNoToolItsGuardRefuses(t *testing.T) {
	refuse := WithGuard(context.Background(), func(tools.Tool) error { return errors.New("not yours any more") })
	for ctx, want := range map[context.Context]int{refuse: 0, context.Background(): 1} {
		tool := &fakeTool{name: "do.it", res: tools.SuccessResult("ok")}
		rec := &callRecorder{}
		rec.from(ctx)
		if _, err := execTool(ctx, tool, nil, rec, nil); (err != nil) != (want == 0) || tool.ran != want {
			t.Errorf("in the session: ran %d, want %d (%v)", tool.ran, want, err)
		}
		tool.ran = 0
		token, done := OpenTurn(ctx, []tools.Tool{tool})
		res, err := CallTurnTool(context.Background(), token, "do.it", nil)
		done()
		if err != nil || res.IsError != (want == 0) || tool.ran != want {
			t.Errorf("over the turn's token: ran %d, want %d (%v)", tool.ran, want, err)
		}
	}
}

// A tool runs under a context of the engine's own, which has none of the
// turn's values: what the turn carries is put back.
func TestAToolGetsWhatTheTurnCarries(t *testing.T) {
	type key struct{}
	put := func(ctx context.Context) context.Context { return context.WithValue(ctx, key{}, "said") }
	c := &callRecorder{}
	c.from(WithCarry(context.Background(), put))
	if got := c.sourced(context.Background()).Value(key{}); got != "said" {
		t.Errorf("the tool's context carries %v", got)
	}
	c.from(context.Background())
	if got := c.sourced(context.Background()).Value(key{}); got != nil {
		t.Errorf("the next turn still carries %v", got)
	}
}
