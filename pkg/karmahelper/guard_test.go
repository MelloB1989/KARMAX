package karmahelper

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/memory"
	"github.com/MelloB1989/karmax/internal/tools"
	"github.com/MelloB1989/karmax/internal/toolscope"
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

// Both guards hold together: scope first, then lease. A refused call is
// recorded, and a refusal never counts as the turn having acted.
func TestScopeThenLeaseAndARefusalIsNotActing(t *testing.T) {
	toolscope.Set(toolscope.Rules{People: true})
	t.Cleanup(func() { toolscope.Set(toolscope.Rules{}) })
	dana := memory.WithSource(context.Background(), memory.ChatSource("whatsapp", "", "dana@example", "dana", "m1", time.Now()))
	lost := func(ctx context.Context) context.Context {
		return WithGuard(ctx, func(tools.Tool) error { return errors.New("not yours any more") })
	}
	for _, c := range []struct {
		name   string
		ctx    context.Context
		scope  bool // the scope's refusal is what the model is told
		refuse bool
	}{
		{"out of scope, lease held", dana, true, true},
		{"out of scope, lease lost", lost(dana), true, true},
		{"in scope, lease lost", lost(context.Background()), false, true},
		{"in scope, lease held", context.Background(), false, false},
	} {
		ran := 0
		rec := &callRecorder{once: true}
		rec.from(c.ctx)
		out, err := execTool(c.ctx, mailTool{&ran}, nil, rec, nil)
		said := out
		if err != nil {
			said += err.Error()
		}
		if ran != map[bool]int{true: 0, false: 1}[c.refuse] {
			t.Errorf("%s: ran %d", c.name, ran)
		}
		if strings.Contains(said, "operator's own data") != c.scope {
			t.Errorf("%s: told %q", c.name, said)
		}
		if len(rec.calls) != 1 {
			t.Errorf("%s: %d calls recorded, want 1", c.name, len(rec.calls))
		}
		if rec.acted() == c.refuse || rec.spent() == c.refuse {
			t.Errorf("%s: acted %v, spent %v", c.name, rec.acted(), rec.spent())
		}

		ran = 0
		token, done := OpenTurn(c.ctx, []tools.Tool{mailTool{&ran}})
		res, err := CallTurnTool(c.ctx, token, "gmail.read", nil)
		done()
		if err != nil || res.IsError != c.refuse || ran != map[bool]int{true: 0, false: 1}[c.refuse] {
			t.Errorf("%s over the turn's token: ran %d, %+v %v", c.name, ran, res, err)
		}
	}
}
