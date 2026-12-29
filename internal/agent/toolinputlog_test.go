package agent

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"go.uber.org/zap"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/memory"
	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/internal/tools"
	"github.com/MelloB1989/karmax/internal/tools/builtin"
	"github.com/MelloB1989/karmax/internal/views"
)

// The event log keeps which view was saved and how large it was, never the
// page, whether a session or the agent's own turn called the tool, and also
// when the page was refused.
func TestThePageOfAViewStaysOutOfTheEventLog(t *testing.T) {
	dir := t.TempDir()
	st, err := store.New(filepath.Join(dir, "t.db"), zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	kept, err := views.Open(filepath.Join(dir, "views"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { kept.Close() })
	a := NewAgent(AgentDef{ID: "a", Name: "A", Provider: "openai", Model: "gpt-4o"}, bus.NewLog(st, "", zap.NewNop()), st,
		memory.NewManager("a", "a", dir, st, zap.NewNop()), nil, nil, zap.NewNop())
	a.allTools = []tools.Tool{&builtin.ViewsSaveTool{Store: kept}}

	in := map[string]any{"id": "day", "title": "The day", "icon": "sun", "html": "<p>SECRET-WORDS</p>", "css": ".SECRET-WORDS { color: red; }"}
	if res, err := a.ExecuteTool(context.Background(), "views.save", in); err != nil || res.IsError {
		t.Fatalf("saving: %v %+v", err, res)
	}
	if p, err := kept.Get("day"); err != nil || !strings.Contains(p.HTML, "SECRET-WORDS") {
		t.Errorf("the view itself has to be whole: %+v %v", p, err)
	}
	refused := map[string]any{"id": "day", "title": "The day", "html": "<script>SECRET-WORDS</script>"}
	if res, _ := a.ExecuteTool(context.Background(), "views_save", refused); !res.IsError {
		t.Error("a script was saved")
	}
	a.toolCalled("views_save", in)
	a.toolCalled("another_tool", map[string]any{"text": "as it is"})

	events, err := st.RecentLogEvents("", string(bus.EventToolCalled), 10)
	if err != nil || len(events) != 4 {
		t.Fatalf("%d events, %v; want 4", len(events), err)
	}
	raw, _ := json.Marshal(events)
	for what, want := range map[string]int{"SECRET-WORDS": 0, "The day": 3, "19 bytes": 2, "as it is": 1} {
		if n := strings.Count(string(raw), what); n != want {
			t.Errorf("%q stands there %d times, want %d: %s", what, n, want, raw)
		}
	}
}
