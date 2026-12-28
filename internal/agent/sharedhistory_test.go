package agent

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/memory"
	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/internal/tools"
	"github.com/MelloB1989/karmax/pkg/karmahelper"
	"go.uber.org/zap"
)

// apiAgent is a started agent on the API. asked is what the model was sent
// since the last look.
func apiAgent(t *testing.T, scopes memory.Scoping) (a *Agent, asked func() string) {
	t.Helper()
	var mu sync.Mutex
	var bodies strings.Builder
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		bodies.Write(body)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"m","type":"message","role":"assistant","model":"claude-test","stop_reason":"end_turn",
"content":[{"type":"text","text":"noted"}],"usage":{"input_tokens":1,"output_tokens":1}}`)
	}))
	t.Cleanup(srv.Close)
	t.Setenv("ANTHROPIC_BASE_URL", srv.URL)
	t.Setenv("ANTHROPIC_API_KEY", "k-test")
	t.Setenv("ANTHROPIC_AUTH_TOKEN", "")
	t.Setenv("KARMAX_COALESCE", "")
	s, err := store.New(filepath.Join(t.TempDir(), "k.db"), zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	mem := memory.NewFactory(t.TempDir(), s, zap.NewNop())
	mem.UseScopes(scopes)
	a = NewAgent(AgentDef{ID: "a", Provider: "anthropic", Model: "claude-test", MaxTokens: 100, RestartPolicy: RestartAlways},
		bus.NewLog(s, "", zap.NewNop()), s, mem.For("a", ""), nil, nil, zap.NewNop())
	ctx, stop := context.WithCancel(context.Background())
	t.Cleanup(stop)
	if err := a.Start(ctx); err != nil {
		t.Fatal(err)
	}
	if err := a.awaitReady(ctx); err != nil {
		t.Fatal(err)
	}
	return a, func() string {
		mu.Lock()
		defer mu.Unlock()
		defer bodies.Reset()
		return bodies.String()
	}
}

type awaySender struct{}

func (awaySender) Send(context.Context, string, string, string) (HarnessTurn, error) {
	return HarnessTurn{Reason: "away"}, nil
}

var theOperators = memory.WithSource(context.Background(), memory.Internal("app"))

func ofChat(chat, message string) context.Context {
	return memory.WithSource(context.Background(), memory.ChatSource("whatsapp", "main", chat, "dana", message, time.Now()))
}

func said(t *testing.T, s *store.Store, chat, id, text string) {
	t.Helper()
	if err := s.SaveChannelMessage(store.StoredChannelMessage{ID: "main/" + id, ChannelID: chat, ChannelType: "whatsapp", SenderID: "dana",
		SenderName: "Dana", Direction: "inbound", Content: text, CreatedAt: time.Now().Add(-time.Hour)}); err != nil {
		t.Fatal(err)
	}
}

// With the rule on, the API session, which every turn of the agent shares, tells
// a turn that is not the operator's nothing of the others' turns, and nothing
// of that turn is told to the others. Its own chat's last messages it may have.
func TestTheAPISessionSharesNothingBetweenRights(t *testing.T) {
	a, asked := apiAgent(t, memory.ScopesOn)
	said(t, a.store, "1@g.us", "old", "the picnic is on friday")
	said(t, a.store, "2@g.us", "theirs", "the lawsuit is settled")
	for name, brain := range map[string]Brain{
		"alone":        a.MainBrain(),
		"as fallback ": NewHarnessBrain(awaySender{}, "agent:a", "agent", a.MainBrain()),
	} {
		ask := func(ctx context.Context, dyn, text string) string {
			t.Helper()
			asked()
			if _, _, err := brain.ProcessMessageWithheld(WithTurnContext(ctx, dyn), text, nil, nil); err != nil {
				t.Fatal(name, err)
			}
			return asked()
		}
		none := func(who, got string, words ...string) {
			t.Helper()
			for _, w := range words {
				if strings.Contains(got, w) {
					t.Errorf("%s: %s was told %q", name, who, w)
				}
			}
		}
		ask(theOperators, "ctx-of-operator", "my salary is SECRET")
		got := ask(ofChat("1@g.us", "m1"), "", "question ONE")
		none("the chat", got, "SECRET", "ctx-of-operator", "lawsuit")
		if !strings.Contains(got, "picnic") || !strings.Contains(got, "question ONE") {
			t.Errorf("%s: the chat's turn lacks its own past or its question: %s", name, got)
		}
		ask(ofChat("1@g.us", "m1"), "ctx-of-chat", "question ONE")
		none("another chat", ask(ofChat("2@g.us", "m2"), "", "question TWO"), "SECRET", "ONE", "picnic", "ctx-of-chat")
		none("nobody known", ask(context.Background(), "", "question THREE"), "SECRET", "ONE", "TWO", "picnic", "lawsuit")
		got = ask(theOperators, "", "go on")
		none("the operator", got, "ONE", "TWO", "THREE", "picnic", "lawsuit", "ctx-of-chat")
		if !strings.Contains(got, "SECRET") {
			t.Errorf("%s: the operator's conversation lost its past", name)
		}
	}
	rows, err := a.store.LoadChatHistory("a", 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range rows {
		if strings.Contains(r.Content, "question") {
			t.Errorf("kept, so told to all after a restart: %q", r.Content)
		}
	}
}

func TestWithoutTheRuleTheAPISessionIsShared(t *testing.T) {
	for _, scopes := range []memory.Scoping{memory.ScopesOff, memory.ScopesShadow, memory.ScopesCount} {
		a, asked := apiAgent(t, scopes)
		said(t, a.store, "1@g.us", "old", "the picnic is on friday")
		for _, ctx := range []context.Context{theOperators, ofChat("1@g.us", "m1"), context.Background()} {
			asked()
			if _, _, err := a.MainBrain().ProcessMessageWithheld(ctx, "WORD", nil, nil); err != nil {
				t.Fatal(err)
			}
		}
		if got := asked(); strings.Count(got, "WORD") != 3 || strings.Contains(got, "picnic") {
			t.Errorf("%v: %s", scopes, got)
		}
		if rows, _ := a.store.LoadChatHistory("a", 0); len(rows) != 6 {
			t.Errorf("%v: %d rows kept, want 6", scopes, len(rows))
		}
	}
}

// A turn that stops to load a tool goes on in the same conversation, as whoever
// it answers.
func TestATurnThatLoadsAToolGoesOnAsTheSame(t *testing.T) {
	r := newR10(t, karmahelper.ProviderClaudeCode, nil)
	var mu sync.Mutex
	var second []memory.Asker
	karmahelper.SetClaudeCodeRunner(func(ctx context.Context, turn karmahelper.ClaudeCodeTurn) (string, error) {
		if strings.Contains(turn.Prompt, "The tools you requested are now available") {
			mu.Lock()
			second = append(second, memory.AskerFrom(ctx))
			mu.Unlock()
		}
		return "done", nil
	})
	t.Cleanup(func() { karmahelper.SetClaudeCodeRunner(nil) })
	var first memory.Asker
	r.a.SetHarnessBrain(&callsBrain{f: func(ctx context.Context, _ string) (string, []karmahelper.ToolCallRecord, error) {
		first = memory.AskerFrom(ctx)
		return "", []karmahelper.ToolCallRecord{{Name: "tools.load", Input: map[string]any{"names": []any{"billing.send"}}}}, nil
	}})
	r.start()
	r.a.mu.Lock()
	r.a.allTools = append(r.a.allTools[:len(r.a.allTools):len(r.a.allTools)], tools.Tool(&billTool{st: r.st, event: "e"}))
	r.a.mu.Unlock()
	if err := r.say("op-1", "e", "send the invoice"); err != nil {
		t.Fatal(err)
	}
	if !r10Wait(10*time.Second, func() bool { mu.Lock(); defer mu.Unlock(); return len(second) > 0 }) {
		t.Fatal("no second call")
	}
	mu.Lock()
	defer mu.Unlock()
	if !first.Operator || second[0].Operator != first.Operator || second[0].Conversation != first.Conversation {
		t.Errorf("the first call answers %+v, the second %+v", first, second[0])
	}
}
