package karmahelper

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/MelloB1989/karmax/internal/memory"
	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/internal/tools"
	"go.uber.org/zap"
)

// ruleSpy asks memory, as a tool that changes one does, whether it may.
type ruleSpy struct {
	sourceSpy
	mgr *memory.Manager
	may bool
}

func (s *ruleSpy) Execute(ctx context.Context, _ map[string]any) (tools.ToolResult, error) {
	s.may, _ = s.mgr.MayTakeAway(ctx, "of-an-unknown-chat")
	return tools.SuccessResult("ok"), nil
}

// A turn's tools change only what its chat may change, whether KARMAX runs them
// itself or the turn calls them back over the API, also when what began the
// turn may change everything.
func TestATurnsToolsHaveTheTurnsRightsOverMemory(t *testing.T) {
	st, err := store.New(filepath.Join(t.TempDir(), "k.db"), zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	spy := &ruleSpy{mgr: memory.NewManager("a", "a", t.TempDir(), st, zap.NewNop())}
	all := memory.WithEveryMemory(context.Background())
	for name, c := range map[string]struct {
		turn context.Context
		may  bool
	}{
		"the operator":   {memory.WithSource(all, memory.Internal("app")), true},
		"a member":       {memory.WithSource(all, memory.Source{Channel: "slack", Conversation: "slack:/C1", Person: "ana"}), false},
		"nobody known":   {memory.WithSource(all, memory.Source{}), false},
		"nothing said":   {context.Background(), false},
		"a config's job": {memory.WithSource(context.Background(), memory.Internal("nightly")), true},
	} {
		rec := &callRecorder{}
		rec.from(c.turn)
		if _, err := execTool(all, spy, nil, rec, nil); err != nil || spy.may != c.may {
			t.Errorf("%s, run here: may %v (%v)", name, spy.may, err)
		}
		token, end := OpenTurn(c.turn, []tools.Tool{spy})
		if _, err := CallTurnTool(all, token, spy.Manifest().Name, nil); err != nil || spy.may != c.may {
			t.Errorf("%s, called back: may %v (%v)", name, spy.may, err)
		}
		end()
	}
}
