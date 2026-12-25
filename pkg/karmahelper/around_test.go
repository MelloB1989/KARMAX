package karmahelper

import (
	"context"
	"testing"

	"github.com/MelloB1989/karmax/internal/tools"
)

// Every way a turn's tool runs, it runs inside the turn's Around: the call is
// over when Around's end is called, and not before.
func TestATurnsToolRunsInsideItsAround(t *testing.T) {
	var log []string
	tool := &fakeTool{name: "do.it", res: tools.SuccessResult("ok")}
	ctx := WithAround(context.Background(), func(tl tools.Tool) func() {
		log = append(log, "start "+tl.Manifest().Name)
		return func() { log = append(log, "end") }
	})
	rec := &callRecorder{}
	rec.from(ctx)
	if _, err := execTool(ctx, tool, nil, rec, nil); err != nil || tool.ran != 1 {
		t.Fatalf("in the session: ran %d (%v)", tool.ran, err)
	}
	token, done := OpenTurn(ctx, []tools.Tool{tool})
	res, err := CallTurnTool(context.Background(), token, "do.it", nil)
	done()
	if err != nil || res.IsError || tool.ran != 2 {
		t.Fatalf("over the turn's token: ran %d, %+v %v", tool.ran, res, err)
	}
	if want := []string{"start do.it", "end", "start do.it", "end"}; len(log) != 4 || log[0] != want[0] || log[1] != want[1] || log[2] != want[2] || log[3] != want[3] {
		t.Fatalf("%q", log)
	}
}
