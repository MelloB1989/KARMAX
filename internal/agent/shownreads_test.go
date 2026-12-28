package agent

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"go.uber.org/zap"

	"github.com/MelloB1989/karmax/internal/memory"
	"github.com/MelloB1989/karmax/internal/store"
)

func savedAfter(ctx context.Context) memory.Source {
	return memory.ChatSource("whatsapp", "", "1@g.us", "u", "m", time.Now()).AfterTurn(ctx)
}

func TestTheProfileAndASummaryCountAsShown(t *testing.T) {
	db := replyTestAgent(t).store
	mgr := memory.NewFactory(t.TempDir(), db, zap.NewNop()).For("a", "a")
	if err := mgr.WriteProfile("# About\n\nLikes tea."); err != nil {
		t.Fatal(err)
	}
	for _, c := range []store.ChatSummary{{ChatJID: "ravi@example", ChatName: "ravi", Summary: "zebra"}, {ChatJID: "1@g.us", ChatName: "all", Summary: "heron", IsGroup: true}} {
		c.Status = "summarized"
		if err := db.UpsertChatSummary(c); err != nil {
			t.Fatal(err)
		}
	}
	turn := func() context.Context { return memory.InTurn(context.Background(), new(memory.Turn)) }
	ctx := turn()
	if _, err := (&profileReadTool{mem: mgr}).Execute(ctx, nil); err != nil {
		t.Fatal(err)
	}
	if s := savedAfter(ctx); s.Apart || !s.Unsure {
		t.Errorf("the profile: %+v", s)
	}
	for q, apart := range map[string]bool{"zebra": true, "heron": false} {
		ctx := turn()
		res, err := (&chatSummaryTool{store: db}).Execute(ctx, map[string]any{"query": q})
		if s := savedAfter(ctx); err != nil || s.Apart != apart || s.Unsure {
			t.Errorf("%s: %+v %+v %v", q, s, res, err)
		}
	}
}

// The main model's own history is a conversation too.
func TestTheMainModelsHistoryIsAConversation(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"m","type":"message","role":"assistant","model":"claude-test","stop_reason":"end_turn","content":[{"type":"text","text":"ok"}],"usage":{"input_tokens":1,"output_tokens":1}}`)
	}))
	defer srv.Close()
	t.Setenv("ANTHROPIC_BASE_URL", srv.URL)
	t.Setenv("ANTHROPIC_API_KEY", "k-test")
	t.Setenv("ANTHROPIC_AUTH_TOKEN", "")
	a := replyTestAgent(t)
	says := func(ctx context.Context) {
		t.Helper()
		m, err := NewMainModelSession(MainModelConfig{Provider: "anthropic", Model: "claude-test", MaxTokens: 100}, nil, a.store, "a", zap.NewNop())
		if err != nil {
			t.Fatal(err)
		}
		if _, _, err := m.ProcessMessage(ctx, "hello"); err != nil {
			t.Fatal(err)
		}
	}
	first, second := memory.InTurn(context.Background(), new(memory.Turn)), memory.InTurn(context.Background(), new(memory.Turn))
	says(first)
	if s := savedAfter(first); s.Apart || s.Unsure {
		t.Fatalf("a new one: %+v", s)
	}
	memory.Saw(first, memory.ChatSource("slack", "w", "D1", "u", "m", time.Now()))
	says(second)
	if s := savedAfter(second); !s.Apart {
		t.Errorf("%+v", s)
	}
}
