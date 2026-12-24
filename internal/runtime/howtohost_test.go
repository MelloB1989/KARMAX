package runtime

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/MelloB1989/karmax/internal/agent"
	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/config"
	"github.com/MelloB1989/karmax/internal/howto"
	"github.com/MelloB1989/karmax/internal/memory"
	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/pkg/loopkit"
	"go.uber.org/zap"
)

// howtoRuntime is a runtime over a store that holds one how-to.
func howtoRuntime(t *testing.T) *KarmaxRuntime {
	t.Helper()
	t.Setenv("KARMAX_MEMORY_SKILLS", "1")
	t.Setenv("WHATSAPP_OPERATOR_CHATS", opChat)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/v1/memories" {
			_, _ = w.Write([]byte(`{"path":"skills/howto/a.md","content":"# Deploy Kestrel\n\n1. Run make image"}`))
			return
		}
		_, _ = w.Write([]byte(`{"memories":[{"path":"skills/howto/a.md","content":"# Deploy Kestrel\n\n1. Run make image","score":0.9}]}`))
	}))
	t.Cleanup(srv.Close)
	db, err := store.New(filepath.Join(t.TempDir(), "k.db"), zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	f := memory.NewFactory(t.TempDir(), db, zap.NewNop())
	t.Cleanup(f.StopAll)
	f.UseScopes(memory.ScopesOn)
	f.UseGitLoom(memory.GitLoomConfig{APIKey: "k", BaseURL: srv.URL, Namespace: "ns"})
	f.UseHowtos(&howto.Recorded{Tasks: map[string]howto.RecordedTask{"Deploy Kestrel": {Fits: true}, "deploy kestrel": {Fits: true}}})
	return &KarmaxRuntime{store: db, log: zap.NewNop(), memory: f, cfg: &config.KarmaxConfig{}}
}

func TestATaskRoundStartsWithTheNoteOfWhoItIsFor(t *testing.T) {
	rt := howtoRuntime(t)
	evt := bus.Event{ID: "e1", Kind: bus.EventCommsMessage, Payload: map[string]any{"channel_type": "whatsapp",
		"karmax_channel_id": "main", "channel_id": teamChat, "sender_id": "someone", "sender_is_operator": true}}
	raw, _ := json.Marshal(evt)
	if _, err := rt.store.StartAgentTurn(store.AgentTurn{ID: "t1", AgentID: "nexus", EventID: "e1", EventKind: string(evt.Kind), EventJSON: string(raw)}); err != nil {
		t.Fatal(err)
	}
	// The operator's own job, whose result goes to a team's chat.
	own := bus.Event{ID: "e2", Kind: bus.EventScheduledJob, Payload: memory.CarrySource(memory.WithSource(context.Background(), memory.Internal("app")), nil)}
	raw, _ = json.Marshal(own)
	if !memory.SourceOf(own).Operator {
		t.Fatal("the job is not the operator's")
	}
	if _, err := rt.store.StartAgentTurn(store.AgentTurn{ID: "t2", AgentID: "nexus", EventID: "e2", EventKind: string(own.Kind), EventJSON: string(raw)}); err != nil {
		t.Fatal(err)
	}
	// Requests in the app: the operator's, and one not known to be theirs.
	for id, operator := range map[string]bool{"r1": true, "r2": false} {
		raw, _ = json.Marshal(agent.Request{ID: id, Kind: agent.RequestChat, Text: "deploy kestrel", Operator: operator})
		if _, err := rt.store.StartAgentTurn(store.AgentTurn{ID: "t-" + id, AgentID: "nexus", EventID: id, EventKind: agent.RequestChat, EventJSON: string(raw)}); err != nil {
			t.Fatal(err)
		}
	}
	for name, c := range map[string]struct {
		task store.Task
		note bool
	}{
		"the operator's, in the app": {store.Task{RequestID: "r1"}, true},
		"no chat, no request":        {store.Task{}, false},
		"no chat, request unknown":   {store.Task{RequestID: "gone"}, false},
		"no chat, somebody's":        {store.Task{RequestID: "r2"}, false},
		"no chat, a team's message":  {store.Task{RequestID: "e1"}, false},
		"in the operator's chat":     {store.Task{ChannelID: "main", Target: opChat}, true},
		"for a team chat":            {store.Task{ChannelID: "main", Target: teamChat, RequestID: "e1"}, false},
		"the operator's for a team":  {store.Task{ChannelID: "main", Target: teamChat, RequestID: "e2"}, false},
		"for a chat not known":       {store.Task{ChannelID: "main", Target: teamChat}, false},
	} {
		c.task.AgentID, c.task.Title, c.task.Goal = "nexus", "Deploy Kestrel", "get it live"
		if got := rt.taskHowto(context.Background(), c.task); strings.Contains(got, "Run make image") != c.note {
			t.Errorf("%s: %q", name, got)
		}
	}
	if who, _ := rt.howtoAsker(store.Task{ChannelID: "main", Target: teamChat, RequestID: "e1"}); who.Operator || who.Conversation == "" {
		t.Errorf("a team chat's task asks as %+v", who)
	}
	t.Setenv("KARMAX_MEMORY_SKILLS", "")
	if got := rt.taskHowto(context.Background(), store.Task{AgentID: "nexus", Title: "Deploy Kestrel", RequestID: "r1"}); got != "" {
		t.Errorf("a note with the switch off: %q", got)
	}
}

func TestALoopIsGivenTheNoteOnlyWhenNoMessageStartedIt(t *testing.T) {
	rt := howtoRuntime(t)
	for kind, want := range map[string]bool{loopkit.TriggerSchedule: true, loopkit.TriggerManual: true, loopkit.TriggerEvent: false} {
		k := &loopKit{rt: rt, loopName: "watch", mem: rt.memory.For("nexus", "nexus"), trigger: loopkit.Trigger{Kind: kind}}
		if got := k.howtoNote(context.Background(), "deploy kestrel"); (got != "") != want {
			t.Errorf("%s: %q", kind, got)
		}
	}
}
