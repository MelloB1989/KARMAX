package api

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/agent"
	"github.com/MelloB1989/karmax/internal/memory"
	"github.com/MelloB1989/karmax/internal/sessiontoken"
	"github.com/MelloB1989/karmax/internal/tools"
	"github.com/MelloB1989/karmax/internal/tools/builtin"
)

// What a session saves or corrects with its own token is filed for the turn it
// is on: a chat's as said in that chat, and corrected only where that chat may
// see it. In the operator's turn and in a loop's, a correction leaves a fact
// with those who could be told it, as the operator's own token does.
func TestATurnWritesMemoryAsWhoeverItAnswers(t *testing.T) {
	srv := newWorkerServer(t)
	srv.mem.UseScopes(memory.ScopesOn)
	mgr := srv.mem.For("a", "a")
	orig := executeAgentTool
	t.Cleanup(func() { executeAgentTool = orig; srv.mem.StopAll() })
	executeAgentTool = func(ctx context.Context, _ *agent.Agent, name string, input map[string]any) (tools.ToolResult, error) {
		if name == "memory.correct" {
			return (&builtin.MemoryCorrectTool{MemoryMgr: mgr}).Execute(ctx, input)
		}
		return (&builtin.MemoryIngestTool{Store: srv.store, MemoryMgr: mgr, AgentID: "a"}).Execute(ctx, input)
	}

	at := func(chat, who string) memory.Source {
		return memory.ChatSource("slack", "", chat, who, "m1", time.Now())
	}
	team := at("C1", "ana")
	team.Group = true
	dm := at("D1", "op")
	dm.Operator, dm.Direct, dm.Audience = true, true, memory.AudienceOperator
	member := at("D2", "bo")
	member.Direct = true
	turns := map[string]memory.Source{"operator": dm, "loop": memory.Internal("loop:digest"), "operator in the group": func() memory.Source {
		s := team
		s.Person = "op"
		return s
	}(), "member": member}
	notes := map[string]*memory.Turn{}
	srv.SetSessionSource(func(run string) memory.Source { return turns[run] }, false)
	srv.SetSessionNotes(func(run string) *memory.Turn { return notes[run] })

	call := func(run, tool string, in map[string]any) (ok bool, said string) {
		t.Helper()
		w, out := do(t, srv, http.MethodPost, "/api/tools/"+tool, sessiontoken.ForSession(workerTok, run), in)
		if w.Code != http.StatusOK {
			t.Fatalf("%s, %s: %d %s", run, tool, w.Code, w.Body)
		}
		ok, _ = out["ok"].(bool)
		return ok, fmt.Sprint(out)
	}
	sees := func(who memory.Source, id string) bool {
		t.Helper()
		ok, err := mgr.As(who.Asker()).Sees(context.Background(), id)
		if err != nil {
			t.Fatal(err)
		}
		return ok
	}
	n := 0
	fact := func(from memory.Source) string {
		t.Helper()
		n++
		id := fmt.Sprintf("fact-%d", n)
		if _, err := mgr.Save(context.Background(), memory.MemoryEntry{ID: id, Role: "memory", Content: fmt.Sprintf("Gate %d opens at nine.", n), Source: from}); err != nil {
			t.Fatal(err)
		}
		return id
	}

	for run, src := range turns {
		notes[run] = new(memory.Turn)
		may := src.Operator || src.Conversation == team.Conversation
		id := fact(team)
		if ok, said := call(run, "memory.correct", map[string]any{"id": id, "content": "The gate opens at ten."}); ok != may {
			t.Errorf("%s corrects the group's fact: %v, want %v: %s", run, ok, may, said)
		}
		if !sees(team, id) {
			t.Errorf("%s: the group lost its fact", run)
		}
		if sees(member, id) {
			t.Errorf("%s: another chat is told the group's fact", run)
		}
		private := fact(dm)
		if ok, _ := call(run, "memory.correct", map[string]any{"id": private, "content": "The gate opens at ten."}); ok != src.Operator {
			t.Errorf("%s corrects the operator's fact: %v", run, ok)
		}
		if sees(team, private) || sees(member, private) {
			t.Errorf("%s: a chat is told the operator's fact", run)
		}

		text := "The " + strings.ReplaceAll(run, " ", "-") + " shed holds the spare keys of the boat."
		if ok, said := call(run, "memory.ingest", map[string]any{"content": text, "category": "context"}); !ok {
			t.Errorf("%s saves nothing: %s", run, said)
		}
		for name, who := range map[string]memory.Source{"operator": dm, "group": team, "member": member} {
			got, err := mgr.As(who.Asker()).Search(context.Background(), memory.Query{Text: text, TopK: 20})
			if err != nil {
				t.Fatal(err)
			}
			told := false
			for _, r := range got {
				told = told || strings.Contains(r.Entry.Content, text)
			}
			if want := who.Operator || who.Conversation == src.Conversation; told != want {
				t.Errorf("what %s saves is told to the %s: %v, want %v", run, name, told, want)
			}
		}
		if ok, _ := call(run, "memory.ingest", map[string]any{"content": "Kites fly on Sunday, " + run, "category": "context", "source_channel": "slack", "source_chat": "C9"}); ok {
			t.Errorf("%s says where a fact is from", run)
		}
	}
}

// A session's token forgets for the turn it is on: in a chat's turn only what
// that chat said, whether or not scopes hold, and not what all of a company may
// read. The operator's turn and a loop's forget anything.
func TestAChatsTurnForgetsOnlyWhatThatChatSaid(t *testing.T) {
	for _, scopes := range []memory.Scoping{memory.ScopesOn, memory.ScopesCount} {
		t.Run(fmt.Sprint(scopes), func(t *testing.T) {
			srv := newWorkerServer(t)
			srv.mem.UseScopes(scopes)
			mgr := srv.mem.For("a", "a")
			orig := executeAgentTool
			t.Cleanup(func() { executeAgentTool = orig; srv.mem.StopAll() })
			executeAgentTool = func(ctx context.Context, _ *agent.Agent, _ string, input map[string]any) (tools.ToolResult, error) {
				return (&builtin.MemoryForgetTool{Store: srv.store, MemoryMgr: mgr, AgentID: "a"}).Execute(ctx, input)
			}
			at := func(chat, who string) memory.Source {
				s := memory.ChatSource("slack", "", chat, who, "m1", time.Now())
				s.Boundary = "acme"
				return s
			}
			dm := at("D1", "op")
			dm.Operator, dm.Direct, dm.Audience = true, true, memory.AudienceOperator
			everyone := at("C2", "cy")
			everyone.Audience = memory.AudienceBoundary
			turns := map[string]memory.Source{"operator": dm, "loop": memory.Internal("loop:digest"), "member": at("C1", "ana")}
			srv.SetSessionSource(func(run string) memory.Source { return turns[run] }, false)
			notes := new(memory.Turn)
			srv.SetSessionNotes(func(string) *memory.Turn { return notes })
			facts := map[string]memory.Source{"its own chat's": at("C1", "bo"), "another chat's": at("C2", "cy"), "the company's": everyone, "the operator's": dm}

			n := 0
			for run, src := range turns {
				for whose, from := range facts {
					for _, by := range []string{"id", "query"} {
						n++
						id, text := fmt.Sprintf("fact-%d", n), strings.Repeat(string(rune('a'+n%26)), 5+n/26)+" "+strings.Repeat(string(rune('b'+n%25)), 7+n/25)
						if _, err := mgr.Save(context.Background(), memory.MemoryEntry{ID: id, Role: "fact", Content: text, Source: from}); err != nil {
							t.Fatal(err)
						}
						in := map[string]any{"id": id}
						if by == "query" {
							in = map[string]any{"query": text}
						}
						w, _ := do(t, srv, http.MethodPost, "/api/tools/memory.forget", sessiontoken.ForSession(workerTok, run), in)
						there, err := mgr.As(dm.Asker()).Sees(context.Background(), id)
						if err != nil {
							t.Fatal(err)
						}
						if want := src.Operator || whose == "its own chat's"; there == want {
							t.Errorf("%s forgets %s by its %s: %v, want %v (%s)", run, whose, by, !there, want, w.Body)
						}
					}
				}
			}
		})
	}
}

// A new fact takes the place of an older one only where the turn could have
// had that one forgotten: any other stays beside it, and the turn is told.
func TestAChatsTurnReplacesOnlyWhatThatChatSaid(t *testing.T) {
	for _, scopes := range []memory.Scoping{memory.ScopesOn, memory.ScopesCount} {
		t.Run(fmt.Sprint(scopes), func(t *testing.T) {
			srv := newWorkerServer(t)
			srv.mem.UseScopes(scopes)
			mgr := srv.mem.For("a", "a")
			orig := executeAgentTool
			t.Cleanup(func() { executeAgentTool = orig; srv.mem.StopAll() })
			executeAgentTool = func(ctx context.Context, _ *agent.Agent, _ string, input map[string]any) (tools.ToolResult, error) {
				return (&builtin.MemoryIngestTool{Store: srv.store, MemoryMgr: mgr, AgentID: "a"}).Execute(ctx, input)
			}
			at := func(chat, who string) memory.Source {
				s := memory.ChatSource("slack", "", chat, who, "m1", time.Now())
				s.Boundary = "acme"
				return s
			}
			dm := at("D1", "op")
			dm.Operator, dm.Direct, dm.Audience = true, true, memory.AudienceOperator
			everyone := at("C2", "cy")
			everyone.Audience = memory.AudienceBoundary
			turns := map[string]memory.Source{"operator": dm, "loop": memory.Internal("loop:digest"), "member": at("C1", "ana")}
			srv.SetSessionSource(func(run string) memory.Source { return turns[run] }, false)
			notes := new(memory.Turn)
			srv.SetSessionNotes(func(string) *memory.Turn { return notes })
			facts := map[string]memory.Source{"its own chat's": at("C1", "bo"), "another chat's": at("C2", "cy"), "the company's": everyone, "the operator's": dm}

			n := 0
			replace := func(run, token, whose string, from memory.Source, want bool) {
				t.Helper()
				n++
				id, word := fmt.Sprintf("fact-%d", n), func(c rune, k int) string { return strings.Repeat(string(c+rune(n%20)), k+n) }
				if _, err := mgr.Save(context.Background(), memory.MemoryEntry{ID: id, Role: "fact", Content: word('a', 5) + " " + word('b', 7), Source: from}); err != nil {
					t.Fatal(err)
				}
				now := word('c', 6) + " " + word('d', 8)
				w, _ := do(t, srv, http.MethodPost, "/api/tools/memory.ingest", token, map[string]any{"content": now, "category": "context", "replaces": id})
				there, err := mgr.As(dm.Asker()).Sees(context.Background(), id)
				if err != nil {
					t.Fatal(err)
				}
				if there == want {
					t.Errorf("%s replaces %s: %v, want %v (%s)", run, whose, !there, want, w.Body)
				}
				if stays := strings.Contains(w.Body.String(), id+" stays"); stays == want {
					t.Errorf("%s is told that %s stays: %v, want %v (%s)", run, whose, stays, !want, w.Body)
				}
				if found, err := mgr.Recall(context.Background(), memory.Query{Text: now, TopK: 5}, dm.Asker()); err != nil || !strings.Contains(fmt.Sprint(found.Results), now) {
					t.Errorf("%s: the new fact beside %s was not saved (%v)", run, whose, err)
				}
			}
			for whose, from := range facts {
				for run, src := range turns {
					replace(run, sessiontoken.ForSession(workerTok, run), whose, from, src.Operator || whose == "its own chat's" && run == "member")
				}
				replace("the operator's own token", fullTok, whose, from, true)
			}
		})
	}
}
