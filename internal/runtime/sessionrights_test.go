package runtime

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/agent"
	"github.com/MelloB1989/karmax/internal/circle"
	"github.com/MelloB1989/karmax/internal/harness"
	"github.com/MelloB1989/karmax/internal/memory"
	"github.com/MelloB1989/karmax/internal/store"
	"go.uber.org/zap"
)

// rightsRig is a runtime whose sessions write what they are told to heard,
// after the id of the conversation they run.
func rightsRig(t *testing.T, scopes memory.Scoping) (rt *KarmaxRuntime, heard func() string) {
	t.Helper()
	rt = sessionRuntime(t)
	log := filepath.Join(t.TempDir(), "heard")
	bin := filepath.Join(t.TempDir(), "claude")
	script := "#!/bin/bash\nwhile IFS= read -r line; do\n  printf '%s\\n' \"$line\" >> " + log + "\n" +
		"  echo '{\"type\":\"result\",\"subtype\":\"success\",\"is_error\":false,\"result\":\"ok\",\"num_turns\":1,\"duration_ms\":10,\"usage\":{}}'\ndone\n"
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	rt.memory.UseScopes(scopes)
	rt.harness = harness.New(harness.Config{Binary: bin, WorkdirRoot: t.TempDir(), MaxLive: 8, Env: os.Environ(),
		Policies: map[string]harness.Policy{"agent": {TurnTimeout: 5 * time.Second, Idle: time.Hour}},
	}, harnessStore{rt.store}, harness.NewBreaker(0.95, nil), harnessLog{zap.NewNop()}, nil)
	t.Cleanup(rt.harness.Shutdown)
	return rt, func() string {
		b, _ := os.ReadFile(log)
		_ = os.Remove(log)
		return string(b)
	}
}

func chatTurnOf(chat, message string) context.Context {
	return memory.WithSource(context.Background(), memory.ChatSource("whatsapp", "main", chat, "dana", message, time.Now()))
}

var operatorsTurn = memory.WithSource(context.Background(), memory.Internal("app"))

// The three ways into a named session: an agent's turn, a loop's, and the tool.
func waysIn(rt *KarmaxRuntime) map[string]struct {
	key  string
	send func(ctx context.Context, text string) error
} {
	type way = struct {
		key  string
		send func(ctx context.Context, text string) error
	}
	return map[string]way{
		"agent": {"agent:a", func(ctx context.Context, text string) error {
			_, err := rt.harnessSender().Send(ctx, "agent:a", "agent", text)
			return err
		}},
		"loop": {"digest/main", func(ctx context.Context, text string) error {
			_, _, err := (&loopSession{rt: rt, loop: "digest", key: "main", kind: "agent", from: memory.SourceFrom(ctx)}).Send(ctx, text)
			return err
		}},
		"tool": {"shared", func(ctx context.Context, text string) error {
			_, err := (&harnessSendTool{ref: &harnessRef{rt: rt}}).Execute(ctx, map[string]any{"key": "shared", "text": text, "kind": "agent"})
			return err
		}},
	}
}

func liveUnder(rt *KarmaxRuntime, base string) (all []string) {
	for _, k := range rt.harness.Live() {
		if b, _ := circle.SessionKeyOf(k); b == base {
			all = append(all, k)
		}
	}
	return all
}

// With the rule on, turns of people with different rights never continue one
// conversation; a chat's own does go on, and so does the operator's, as it was.
func TestTurnsOfDifferentRightsShareNoSession(t *testing.T) {
	rt, _ := rightsRig(t, memory.ScopesOn)
	for name, way := range waysIn(rt) {
		for _, ctx := range []context.Context{operatorsTurn, chatTurnOf("1@g.us", "m1"), chatTurnOf("2@g.us", "m2"), context.Background(),
			chatTurnOf("1@g.us", "m3"), operatorsTurn, context.Background()} {
			if err := way.send(ctx, "hello"); err != nil {
				t.Fatal(name, err)
			}
		}
		live := liveUnder(rt, way.key)
		if len(live) != 4 {
			t.Errorf("%s: sessions %q, want the operator's, two chats' and nobody's", name, live)
		}
		for _, k := range live {
			rec, err := rt.store.GetHarnessSession(k)
			want := int64(2)
			if strings.Contains(k, "2@g.us") {
				want = 1
			}
			if err != nil || rec == nil || int64(rec.Turns) != want {
				t.Errorf("%s: %q: %+v, %v; want %d turns", name, k, rec, err, want)
			}
		}
		if own, _ := rt.store.GetHarnessSession(way.key); own == nil {
			t.Errorf("%s: the operator's session lost its key", name)
		}
	}
}

func TestWithoutTheRuleSessionsAreAsTheyWere(t *testing.T) {
	for _, scopes := range []memory.Scoping{memory.ScopesOff, memory.ScopesShadow, memory.ScopesCount} {
		rt, heard := rightsRig(t, scopes)
		heardIn(t, rt, "1@g.us", "old", "the picnic is on friday")
		for name, way := range waysIn(rt) {
			for _, ctx := range []context.Context{chatTurnOf("1@g.us", "m1"), operatorsTurn, context.Background()} {
				if err := way.send(ctx, "hello"); err != nil {
					t.Fatal(name, err)
				}
			}
			if live := liveUnder(rt, way.key); len(live) != 1 || live[0] != way.key {
				t.Errorf("%v, %s: %q", scopes, name, live)
			}
		}
		if text := heard(); strings.Contains(text, "picnic") {
			t.Errorf("%v: told of the past: %s", scopes, text)
		}
	}
}

func heardIn(t *testing.T, rt *KarmaxRuntime, chat, id, text string) {
	t.Helper()
	if err := rt.store.SaveChannelMessage(store.StoredChannelMessage{ID: "main/" + id, ChannelID: chat, ChannelType: "whatsapp", SenderID: "dana",
		SenderName: "Dana", Direction: "inbound", Content: text, CreatedAt: time.Now().Add(-time.Hour)}); err != nil {
		t.Fatal(err)
	}
}

// A chat's session begins without the main one's history, so it is told once
// what was said in its own chat, and never what was said in another.
func TestAChatsSessionIsToldItsOwnPastOnce(t *testing.T) {
	rt, heard := rightsRig(t, memory.ScopesOn)
	heardIn(t, rt, "1@g.us", "old", "the picnic is on friday")
	heardIn(t, rt, "1@g.us", "m1", "which day was it")
	heardIn(t, rt, "2@g.us", "theirs", "the lawsuit is settled")
	for name, way := range waysIn(rt) {
		if err := way.send(chatTurnOf("1@g.us", "m1"), "which day was it"); err != nil {
			t.Fatal(name, err)
		}
		first := heard()
		if !strings.Contains(first, "picnic") || strings.Contains(first, "lawsuit") || strings.Count(first, "which day was it") != 1 {
			t.Errorf("%s, first turn: %s", name, first)
		}
		if err := way.send(chatTurnOf("1@g.us", "m2"), "and where"); err != nil {
			t.Fatal(name, err)
		}
		if again := heard(); strings.Contains(again, "picnic") {
			t.Errorf("%s, second turn: %s", name, again)
		}
		for _, ctx := range []context.Context{operatorsTurn, context.Background()} {
			if err := way.send(ctx, "hello"); err != nil {
				t.Fatal(name, err)
			}
		}
		if text := heard(); strings.Contains(text, "picnic") || strings.Contains(text, "lawsuit") {
			t.Errorf("%s: a turn of no chat is told a chat's past: %s", name, text)
		}
	}
}

// What a loop or a caller closes is the session its own turns went to.
func TestClosingIsForOnesOwnSession(t *testing.T) {
	rt, _ := rightsRig(t, memory.ScopesOn)
	ctx := chatTurnOf("1@g.us", "m1")
	for name, closed := range map[string]func(context.Context) error{
		"loop": func(ctx context.Context) error {
			return (&loopSession{rt: rt, loop: "digest", key: "main", kind: "agent", from: memory.SourceFrom(ctx)}).Close()
		},
		"tool": func(ctx context.Context) error {
			_, err := (&harnessCloseTool{ref: &harnessRef{rt: rt}}).Execute(ctx, map[string]any{"key": "shared"})
			return err
		},
	} {
		way := waysIn(rt)[name]
		for _, c := range []context.Context{ctx, operatorsTurn} {
			if err := way.send(c, "hello"); err != nil {
				t.Fatal(err)
			}
		}
		if err := closed(ctx); err != nil {
			t.Fatal(err)
		}
		if live := liveUnder(rt, way.key); len(live) != 1 || live[0] != way.key {
			t.Errorf("%s: left %q, want the operator's alone", name, live)
		}
	}
}

// A caller of the operator's cannot put what the operator may know into another
// chat's session by its key.
func TestTheOperatorsTurnDoesNotGoToAChatsSession(t *testing.T) {
	rt, _ := rightsRig(t, memory.ScopesOn)
	theirs := circle.SessionKeyFor("shared", memory.SourceFrom(chatTurnOf("1@g.us", "m")).Asker())
	res, err := (&harnessSendTool{ref: &harnessRef{rt: rt}}).Execute(operatorsTurn, map[string]any{"key": theirs, "text": "x", "kind": "agent"})
	if err != nil || !res.IsError {
		t.Errorf("%+v, %v", res, err)
	}
}

// A turn nobody waited for is still reported by the agent whose session ran it.
func TestAChatsSessionIsStillItsAgents(t *testing.T) {
	key := circle.SessionKeyFor("agent:a", memory.SourceFrom(chatTurnOf("1@g.us", "m")).Asker())
	if evt := backgroundTurnEvent(key, "agent", harness.Turn{}); evt.AgentID != "a" {
		t.Errorf("the event is agent %q's", evt.AgentID)
	}
	if id, ok := agentOfSession(key); !ok || id != "a" {
		t.Errorf("agent %q, %v", id, ok)
	}
	if _, ok := agentOfSession("digest/main"); ok {
		t.Error("a loop's session is an agent's")
	}
}

var _ agent.HarnessSender = harnessSenderFor{}
