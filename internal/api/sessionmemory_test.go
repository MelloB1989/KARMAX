package api

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/agent"
	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/circle"
	"github.com/MelloB1989/karmax/internal/memory"
	"github.com/MelloB1989/karmax/internal/sessiontoken"
	"github.com/MelloB1989/karmax/internal/tools"
)

// overMCP calls a memory tool as Claude Code does, with the session's token.
func overMCP(t *testing.T, srv *Server, cred, tool string, args map[string]any) (string, bool) {
	t.Helper()
	post := func(_ context.Context, route string, body map[string]any) (string, bool, error) {
		w, out := do(t, srv, "POST", "/api/memory/"+route, cred, body)
		if w.Code != http.StatusOK && out["text"] == nil {
			return w.Body.String(), true, nil
		}
		text, _ := out["text"].(string)
		failed, _ := out["failed"].(bool)
		return text, failed, nil
	}
	req, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": map[string]any{"name": tool, "arguments": args}})
	var out bytes.Buffer
	if err := circle.ServeMemory(t.Context(), bytes.NewReader(append(req, '\n')), &out, post, nil); err != nil {
		t.Fatal(err)
	}
	var got struct {
		Result struct {
			Content []struct{ Text string }
			IsError bool
		}
	}
	if err := json.Unmarshal(out.Bytes(), &got); err != nil || len(got.Result.Content) != 1 {
		t.Fatalf("%v: %s", err, out.Bytes())
	}
	return got.Result.Content[0].Text, got.Result.IsError
}

// Whom a session answers decides what its recall_memory gives, at each call: one
// session may answer several chats, one after another.
func TestASessionsRecallIsItsTurns(t *testing.T) {
	srv := newWorkerServer(t)
	srv.mem.UseScopes(memory.ScopesOn)
	group := memory.ChatSource("whatsapp", "main", "1@g.us", "dana", "m1", time.Now())
	other := memory.ChatSource("whatsapp", "main", "2@g.us", "ravi", "m2", time.Now())
	member := memory.ChatSource("whatsapp", "main", "dana@example", "dana", "m3", time.Now())
	member.Direct = true
	thread := memory.SourceOf(bus.WithConversation(bus.Event{Kind: bus.EventWebhookFired, Payload: map[string]any{"source": "gchat"}},
		bus.Conversation{Channel: "gchat", ID: "work/spaces/G/threads/T", Wider: "work/spaces/G"}))
	space := memory.ChatSource("gchat", "work", "spaces/G", "dana", "m4", time.Now())
	mgr := srv.mem.For("", srv.defaultNamespace())
	for word, from := range map[string]memory.Source{"ofthegroup": group, "oftheother": other, "ofthemember": member, "ofthespace": space,
		"oftheoperator": memory.Internal("app"), "ofnobody": {}} {
		if _, err := mgr.Save(t.Context(), memory.MemoryEntry{Content: "The zebra note " + word + ".", Source: from}); err != nil {
			t.Fatal(err)
		}
	}
	all := []string{"ofthegroup", "oftheother", "ofthemember", "ofthespace", "oftheoperator", "ofnobody"}
	var now memory.Source
	srv.SetSessionSource(func(run string) memory.Source {
		if run != "run" {
			return memory.Source{}
		}
		return now
	}, false)
	// One session and one token throughout: only the turn changes.
	for _, shared := range []string{workerTok, sessionTok} {
		cred := sessiontoken.ForSession(shared, "run")
		for _, c := range []struct {
			name string
			turn memory.Source
			want []string
		}{
			{"a group", group, []string{"ofthegroup"}},
			{"another group on the same session", other, []string{"oftheother"}},
			{"a member's direct chat", member, []string{"ofthemember"}},
			{"a thread of a space", thread, []string{"ofthespace"}},
			{"the operator", memory.Internal("app"), all},
			{"a loop", memory.Internal("digest"), all},
			{"the first group again", group, []string{"ofthegroup"}},
			{"between turns", memory.Source{}, nil},
		} {
			now = c.turn
			text, failed := overMCP(t, srv, cred, "recall_memory", map[string]any{"query": "zebra"})
			var got []string
			for _, w := range all {
				if strings.Contains(text, w) {
					got = append(got, w)
				}
			}
			if failed || !slices.Equal(got, c.want) {
				t.Errorf("%s: told %v, want %v (%q)", c.name, got, c.want, text)
			}
			if len(c.want) > 0 && !strings.HasPrefix(text, "- ") {
				t.Errorf("%s: not a list as GitLoom's server gives: %q", c.name, text)
			}
		}
	}
}

func TestASessionsMemoryToolsRefuseWhatSaysNothing(t *testing.T) {
	srv := newWorkerServer(t)
	cred := sessiontoken.ForSession(workerTok, "run")
	for _, c := range []struct {
		tool string
		args map[string]any
	}{
		{"recall_memory", map[string]any{}}, {"recall_memory", map[string]any{"query": "x", "since": "last week"}},
		{"recall_memory", map[string]any{"query": "x", "time_field": "never"}}, {"save_memory", map[string]any{"fact": " "}},
		{"find_skill", map[string]any{}}, {"forget_memory", map[string]any{"path": "x"}},
	} {
		if text, failed := overMCP(t, srv, cred, c.tool, c.args); !failed || text == "" {
			t.Errorf("%s %v: %q, failed %v", c.tool, c.args, text, failed)
		}
	}
	if w, _ := do(t, srv, "POST", "/api/memory/save", sessiontoken.ForSession(sessionTok, "run"), map[string]any{"fact": "x"}); w.Code != http.StatusForbidden {
		t.Errorf("a one-shot session saves: %d", w.Code)
	}
	member := memory.ChatSource("whatsapp", "main", "dana@example", "dana", "m3", time.Now())
	for name, c := range map[string]struct {
		from memory.Source
		code int
	}{"a member's": {member, http.StatusForbidden}, "nobody's": {memory.Source{}, http.StatusForbidden},
		"the operator's": {memory.Internal("app"), http.StatusOK}, "a loop's": {memory.Internal("loop:digest"), http.StatusOK}} {
		var from memory.Source
		orig := executeAgentTool
		executeAgentTool = func(ctx context.Context, _ *agent.Agent, _ string, _ map[string]any) (tools.ToolResult, error) {
			from = memory.SourceFrom(ctx)
			return tools.SuccessResult("Saved."), nil
		}
		w, _ := do(t, srv, "POST", "/api/memory/save", sessiontoken.ForSource(sessionTok, c.from.Asker().Source()), map[string]any{"fact": "x"})
		executeAgentTool = orig
		if w.Code != c.code || c.code == http.StatusOK && (!from.Operator || from.Channel != c.from.Channel || from.Audience != memory.AudienceOperator) {
			t.Errorf("%s one-shot: %d, saved from %+v", name, w.Code, from)
		}
	}
}

// What a session saves is from the turn it is on, when that turn notes what it
// was shown. Without such a note nobody can say what the fact may repeat.
func TestASessionsSaveIsFromItsTurn(t *testing.T) {
	srv := newWorkerServer(t)
	group := memory.ChatSource("whatsapp", "main", "1@g.us", "dana", "m1", time.Now())
	srv.SetSessionSource(func(string) memory.Source { return group }, false)
	turn := new(memory.Turn)
	srv.SetSessionNotes(func(run string) *memory.Turn {
		if run == "noted" {
			return turn
		}
		return nil
	})
	var from memory.Source
	var in map[string]any
	orig := executeAgentTool
	t.Cleanup(func() { executeAgentTool = orig })
	executeAgentTool = func(ctx context.Context, _ *agent.Agent, name string, input map[string]any) (tools.ToolResult, error) {
		if name != "memory.ingest" {
			t.Errorf("runs %s", name)
		}
		from, in = memory.SourceFrom(ctx).AfterTurn(ctx), input
		return tools.SuccessResult("Saved it."), nil
	}
	save := func(run string) {
		if text, failed := overMCP(t, srv, sessiontoken.ForSession(workerTok, run), "save_memory",
			map[string]any{"fact": "The pump is blue.", "tags": []string{"pump", "blue"}, "occurred_at": "2026-03-02"}); failed || text != "Saved it." {
			t.Errorf("%q %v", text, failed)
		}
	}
	save("noted")
	if from.Conversation != group.Conversation || from.Audience != group.Conversation {
		t.Errorf("saved as from %+v", from)
	}
	if in["content"] != "The pump is blue." || in["tags"] != "pump,blue" || in["occurred_at"] != "2026-03-02" {
		t.Errorf("saved %v", in)
	}
	memory.Saw(memory.InTurn(t.Context(), turn), memory.Source{}) // it ran a shell
	if save("noted"); from.Audience != memory.AudienceOperator {
		t.Errorf("after a read of nobody knows what: %+v", from)
	}
	if save("other"); from.Known() {
		t.Errorf("with no note of its reads: %+v", from)
	}
}
