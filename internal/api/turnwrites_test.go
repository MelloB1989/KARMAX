package api

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/agent"
	"github.com/MelloB1989/karmax/internal/circle"
	"github.com/MelloB1989/karmax/internal/memory"
	"github.com/MelloB1989/karmax/internal/sessiontoken"
	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/internal/tools"
	"github.com/MelloB1989/karmax/internal/tools/builtin"
	"github.com/MelloB1989/karmax/internal/toolscope"
	"github.com/MelloB1989/karmax/pkg/karmahelper"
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

// Whatever tool a session's turn changes or removes a memory with, the rule is
// one (memory.MayTakeAway): a chat's own facts, and for the operator any.
func TestNoToolOfAChatsTurnChangesWhatThatChatDidNotSay(t *testing.T) {
	type call struct {
		tool, review string // review: the resolution, for a question about the fact
		in           func(id, now string) map[string]any
	}
	calls := map[string]call{
		"forget": {tool: "memory.forget", in: func(id, _ string) map[string]any { return map[string]any{"id": id} }},
		"ingest": {tool: "memory.ingest", in: func(id, now string) map[string]any {
			return map[string]any{"content": now, "category": "context", "replaces": id}
		}},
		"correct":        {tool: "memory.correct", in: func(id, now string) map[string]any { return map[string]any{"id": id, "content": now} }},
		"review forgets": {tool: "review.resolve", review: "forgotten"},
		"review drops":   {tool: "review.resolve", review: "dropped"},
		"review updates": {tool: "review.resolve", review: "updated"},
	}
	for _, people := range []string{"off", "on"} {
		for name, scopes := range map[string]memory.Scoping{"off": memory.ScopesOff, "shadow": memory.ScopesShadow, "count": memory.ScopesCount, "on": memory.ScopesOn} {
			t.Run("people="+people+" scopes="+name, func(t *testing.T) {
				circle.SetGate(people == "on", func(string, circle.Circle, error) {})
				toolscope.Set(toolscope.Rules{People: people == "on"})
				t.Cleanup(func() { circle.SetGate(false, nil); toolscope.Set(toolscope.Rules{}) })
				srv := newWorkerServer(t)
				srv.mem.UseScopes(scopes)
				mgr := srv.mem.For("a", "a")
				orig := executeAgentTool
				t.Cleanup(func() { executeAgentTool = orig; srv.mem.StopAll() })
				held := map[string]tools.Tool{
					"memory.forget":  &builtin.MemoryForgetTool{Store: srv.store, MemoryMgr: mgr, AgentID: "a"},
					"memory.ingest":  &builtin.MemoryIngestTool{Store: srv.store, MemoryMgr: mgr, AgentID: "a"},
					"memory.correct": &builtin.MemoryCorrectTool{MemoryMgr: mgr},
					"review.resolve": &builtin.ReviewResolveTool{Store: srv.store, MemoryMgr: mgr, AgentID: "a"},
				}
				executeAgentTool = func(ctx context.Context, _ *agent.Agent, name string, input map[string]any) (tools.ToolResult, error) {
					return held[name].Execute(ctx, input)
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
				ours := at("C1", "bo")
				ours.Audience = memory.AudienceBoundary
				turns := map[string]memory.Source{"operator": dm, "loop": memory.Internal("loop:digest"), "nobody": {}, "member": at("C1", "ana")}
				srv.SetSessionSource(func(run string) memory.Source { return turns[run] }, false)
				notes := new(memory.Turn)
				srv.SetSessionNotes(func(string) *memory.Turn { return notes })
				facts := map[string]memory.Source{"its own chat's": at("C1", "bo"), "its own, for the company": ours, "another chat's": at("C2", "cy"), "the company's": everyone, "the operator's": dm, "nobody knows whose": {}}

				n := 0
				for how, c := range calls {
					for whose, from := range facts {
						for _, by := range []string{"token/operator", "token/loop", "token/nobody", "token/member", "turn/operator", "turn/loop", "turn/nobody", "turn/member",
							"the operator's own token"} {
							door, run, _ := strings.Cut(by, "/")
							n++
							id, word := fmt.Sprintf("fact-%d", n), func(k int) string { return fmt.Sprintf("%c%cword%dx%d", 'a'+n%26, 'a'+n/26, n, k) }
							was, now := word(1)+" "+word(2), word(3)+" "+word(4)
							if _, err := mgr.Save(context.Background(), memory.MemoryEntry{ID: id, Role: "fact", Content: was, Source: from}); err != nil {
								t.Fatal(err)
							}
							var in map[string]any
							if c.review == "" {
								in = c.in(id, now)
							} else {
								if err := srv.store.CreateReview(store.StoredReview{ID: "r" + id, Namespace: "a", TargetKind: "memory", TargetID: id, DedupKey: id, Question: "still so?"}); err != nil {
									t.Fatal(err)
								}
								in = map[string]any{"id": "r" + id, "resolution": c.review, "new_content": now}
							}
							token, any, query := sessiontoken.ForSession(workerTok, run), turns[run].Operator, ""
							switch door {
							case "turn": // the token of one turn, shown by a session that holds the operator's
								grant, end := karmahelper.OpenTurn(memory.InTurn(memory.WithSource(context.Background(), turns[run]), new(memory.Turn)), []tools.Tool{held[c.tool]})
								t.Cleanup(end)
								token, query = fullTok, "?turn="+grant
							case "the operator's own token":
								token, any = fullTok, true
							}
							w, _ := do(t, srv, http.MethodPost, "/api/tools/"+c.tool+query, token, in)
							// From the table: the index behind Recall is up to 10 seconds old.
							found, err := srv.store.SearchMemoryEntries("a", was, 3)
							if err != nil {
								t.Fatal(err)
							}
							changed := !strings.Contains(fmt.Sprint(found), was)
							may := any || run == "member" && strings.HasPrefix(whose, "its own")
							// A review is the operator's to answer where others are kept from it.
							// With people on, a question is the operator's alone to answer.
							if !any && people == "on" && c.review != "" {
								may = false
							}
							if changed != may {
								t.Errorf("%s, %s: %s changed %v, want %v (%d %s); found %+v", how, by, whose, changed, may, w.Code, w.Body, found)
							}
							if c.review != "" && !may {
								if r, err := srv.store.GetReview("r" + id); err != nil || !r.Answerable() {
									t.Errorf("%s, %s: the question about %s was closed (%v)", how, by, whose, err)
								}
							}
						}
					}
				}
			})
		}
	}
}
