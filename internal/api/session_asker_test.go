package api

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/agent"
	"github.com/MelloB1989/karmax/internal/memory"
	"github.com/MelloB1989/karmax/internal/sessiontoken"
	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/internal/tools"
	"github.com/MelloB1989/karmax/internal/work"
)

// With people or packs on a session reads memory as whoever it answers, never
// as the operator because it is KARMAX's; scopes are off here.
func TestASessionReadsMemoryAsItsAsker(t *testing.T) {
	srv := newSessionTokenServer(t, fullTok)
	srv.SetWorkerToken(workerTok)
	dana := memory.ChatSource("whatsapp", "main", "dana@example", "dana", "m1", time.Now())
	ravi := memory.ChatSource("whatsapp", "main", "ravi@example", "ravi", "m2", time.Now())
	mgr := srv.mem.For("", srv.defaultNamespace())
	for text, from := range map[string]memory.Source{"zebra fact of the operator": memory.Internal("app"), "zebra fact of the chat with d": dana} {
		if _, err := mgr.Save(t.Context(), memory.MemoryEntry{Content: text, Source: from}); err != nil {
			t.Fatal(err)
		}
	}
	answers := map[string]memory.Source{"s-op": memory.Internal("app"), "s-dana": dana, "s-ravi": ravi}
	reads := func(cred string) int {
		w, out := do(t, srv, "GET", "/api/memory/entries?limit=25&q=zebra", cred, nil)
		if w.Code != http.StatusOK {
			t.Fatalf("%d %s", w.Code, w.Body)
		}
		l, _ := out["entries"].([]any)
		return len(l)
	}
	source := func(s string) memory.Source { return answers[s] }
	srv.SetSessionSource(source, true)
	for _, shared := range []string{sessionTok, workerTok} {
		for cred, want := range map[string]int{
			sessiontoken.ForSession(shared, "s-op"): 2, sessiontoken.ForSession(shared, "s-dana"): 1, sessiontoken.ForSession(shared, "s-ravi"): 0,
			sessiontoken.ForSession(shared, "gone"): 0, shared: 0,
			sessiontoken.ForSource(shared, memory.Internal("app")): 2, sessiontoken.ForSource(shared, dana): 1, sessiontoken.ForSource(shared, ravi): 0,
		} {
			if got := reads(cred); got != want {
				_, who := sessiontoken.Read(cred)
				t.Errorf("%s as %+v reads %d, want %d", shared, who, got, want)
			}
		}
	}
	if got := reads(fullTok); got != 2 {
		t.Errorf("the operator reads %d of 2", got)
	}
	// Neither is on: as before.
	srv.SetSessionSource(source, false)
	if got := reads(sessiontoken.ForSession(sessionTok, "s-ravi")); got != 2 {
		t.Errorf("with nothing on a session reads %d of 2", got)
	}
}

// A phone that was just paired speaks as the operator, and whoever holds the
// full token can pair one: the operator hears of it, and has a day to act.
func TestANewPhoneCannotApprove(t *testing.T) {
	srv := newDeviceTestServer(t)
	var told []store.Device
	srv.SetOnPaired(func(d store.Device) { told = append(told, d) })
	_, token, id := pairNew(t, srv)
	if len(told) != 1 || told[0].ID != id || told[0].Name == "" {
		t.Fatalf("told of %+v, want the new phone %s", told, id)
	}
	decide := func(p, decision string) int {
		w, _ := do(t, srv, "POST", "/api/proposals/"+p+"/decision", token, map[string]any{"decision": decision})
		return w.Code
	}
	add := func(p, kind string) {
		if err := srv.store.CreateProposal(store.StoredProposal{ID: p, AgentID: "a", Kind: kind, Title: "Keep it", ProposedAction: "all of it", Floor: store.FloorOff}); err != nil {
			t.Fatal(err)
		}
	}
	for i, kind := range []string{HowtoProposal, "send"} {
		p := fmt.Sprint("p", i)
		add(p, kind)
		if got := decide(p, "approve"); got != http.StatusForbidden {
			t.Errorf("%s: a phone paired just now approves: %d", kind, got)
		}
		if stored, err := srv.store.GetProposal(p); err != nil || stored.Status != "pending" {
			t.Errorf("%s: %+v %v", kind, stored, err)
		}
	}
	if got := decide("p1", "reject"); got != http.StatusOK {
		t.Errorf("a new phone may say no: %d", got)
	}
	age(t, srv, id, NewPhoneWait-time.Minute)
	if got := decide("p0", "approve"); got != http.StatusForbidden {
		t.Errorf("a minute short of a day: %d", got)
	}
	age(t, srv, id, NewPhoneWait)
	if got := decide("p0", "approve"); got != http.StatusOK {
		t.Errorf("a day later: %d", got)
	}
}

// A tool reads as whoever its session answers, and what cannot be cut to a chat
// is not run for one, under the condition of /api/memory/entries.
func TestAToolReadsAsItsSessionsAsker(t *testing.T) {
	srv := newWorkerServer(t)
	dana := memory.ChatSource("whatsapp", "", "dana@example", "dana", "m1", time.Now())
	source := func(run string) memory.Source {
		return map[string]memory.Source{"s-op": memory.Internal("app"), "s-dana": dana}[run]
	}
	ran, who := 0, memory.Asker{}
	orig := executeAgentTool
	t.Cleanup(func() { executeAgentTool = orig })
	executeAgentTool = func(ctx context.Context, _ *agent.Agent, _ string, _ map[string]any) (tools.ToolResult, error) {
		ran++
		if who = memory.AskerFrom(ctx); memory.SourceFrom(ctx).Known() {
			t.Error("what the tool writes would say it came from the chat")
		}
		return tools.SuccessResult("ok"), nil
	}
	call := func(cred, tool string, in map[string]any) int {
		w, _ := do(t, srv, "POST", "/api/tools/"+tool, cred, in)
		return w.Code
	}
	op, chat, nobody := sessiontoken.ForSession(workerTok, "s-op"), sessiontoken.ForSession(workerTok, "s-dana"), sessiontoken.ForSession(workerTok, "s-idle")
	for _, strict := range []bool{true, false} {
		srv.SetSessionSource(source, strict)
		for cred, want := range map[string]memory.Asker{op: memory.Internal("app").Asker(), chat: dana.Asker(), nobody: {}, workerTok: {}} {
			want.Strict = strict
			if code := call(cred, "memory.retrieve", map[string]any{"query": "x"}); code != http.StatusOK || !reflect.DeepEqual(who, want) {
				t.Errorf("strict %v: %d, read as %+v, want %+v", strict, code, who, want)
			}
		}
		if call(fullTok, "memory.retrieve", nil); !reflect.DeepEqual(who, memory.TheOperator) {
			t.Errorf("the operator's own call reads as %+v", who)
		}
		for name, in := range map[string]map[string]any{"profile_read": nil, "profile.update": {"action": "sections"}, "chat_summaries": {"query": "x"}, "sessions.consult": {"question": "x"},
			"harness.transcript": {"key": "x"}, "whatsapp_search_messages": {"query": "x"}, "whatsapp.read": nil, "gchat.messages@work": {"space": "dana@example"}} {
			for cred, allowed := range map[string]bool{op: true, fullTok: true, chat: !strict, nobody: !strict} {
				before := ran
				if code := call(cred, name, in); (code == http.StatusOK) != allowed || (ran > before) != allowed {
					t.Errorf("strict %v: %s: %d, want allowed %v", strict, name, code, allowed)
				}
			}
		}
	}
	srv.SetSessionSource(source, true)
	for in, want := range map[string]int{"dana@example": http.StatusOK, "ravi@example": http.StatusForbidden, "": http.StatusForbidden} {
		if code := call(chat, "whatsapp.read", map[string]any{"chat": in}); code != want {
			t.Errorf("reading chat %q: %d, want %d", in, code, want)
		}
	}
	if code := call(chat, "whatsapp.read", map[string]any{"chat": "dana@example", "list_chats": true}); code != http.StatusForbidden {
		t.Errorf("a chat listed all chats: %d", code)
	}
	if code := call(chat, "profile.update", map[string]any{"action": "write", "content": "x"}); code != http.StatusOK {
		t.Errorf("writing the profile, which shows nothing: %d", code)
	}
}

// A mark quotes two notes, and undoing one changes what every reader is told:
// both are the operator's, whomever a session says it works for.
func TestNoSessionSeesOrUndoesAMark(t *testing.T) {
	srv := newSessionTokenServer(t, fullTok)
	srv.SetWorkerToken(workerTok)
	srv.SetSessionSource(func(string) memory.Source { return memory.Internal("app") }, true)
	srv.SetSessionActor(func(run string) (work.Actor, bool) { return work.Actor{Kind: "session", Session: run}, true })
	undo := map[string]any{"id": "no-such-mark"}
	for _, shared := range []string{sessionTok, workerTok} {
		for _, cred := range []string{shared, sessiontoken.ForSession(shared, "s-op"), sessiontoken.ForSource(shared, memory.Internal("app"))} {
			_, who := sessiontoken.Read(cred)
			if w, _ := do(t, srv, "POST", "/api/memory/marks/undo", cred, undo); w.Code != http.StatusForbidden {
				t.Errorf("%s as %+v undoes: %d %s", shared, who, w.Code, w.Body)
			}
			if w, _ := do(t, srv, "GET", "/api/memory/marks", cred, nil); w.Code != http.StatusForbidden {
				t.Errorf("%s as %+v lists: %d %s", shared, who, w.Code, w.Body)
			}
		}
	}
	if w, _ := do(t, srv, "POST", "/api/memory/marks/undo", fullTok, undo); w.Code != http.StatusNotFound {
		t.Errorf("the operator: %d %s, want no such mark", w.Code, w.Body)
	}
}

// The operator's own list and search hold their rules about people; a
// session's token, or a worker's, whoever it answers, is given none.
func TestTheOperatorsListHoldsTheirRules(t *testing.T) {
	const rule = "Never promise Omar Haddad a discount."
	loom := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"status":"ok","rank":"fused","memories":[{"path":"facts/people/omar-haddad/rules.md","content":"` + rule + `","score":0.9,"updated_at":1}]}`))
	}))
	t.Cleanup(loom.Close)
	srv := newSessionTokenServer(t, fullTok)
	srv.SetWorkerToken(workerTok)
	t.Cleanup(srv.mem.StopAll)
	srv.mem.UseGitLoom(memory.GitLoomConfig{APIKey: "k", BaseURL: loom.URL, Namespace: "ns", PrimaryLocal: srv.defaultNamespace()})
	omar := memory.ChatSource("whatsapp", "", "15550001111@s.whatsapp.net", "15550001111@s.whatsapp.net", "m1", time.Now())
	holds := func(query, cred string) bool {
		w, _ := do(t, srv, "GET", "/api/memory/entries?limit=25"+query, cred, nil)
		if w.Code != http.StatusOK {
			t.Fatalf("%q: %d %s", query, w.Code, w.Body)
		}
		return strings.Contains(w.Body.String(), rule)
	}
	for _, query := range []string{"", "&q=discount"} {
		if !holds(query, fullTok) {
			t.Errorf("%q: the operator is not shown their rule", query)
		}
	}
	for _, shared := range []string{sessionTok, workerTok} {
		for _, cred := range []string{shared, sessiontoken.ForSource(shared, omar)} {
			if holds("&q=discount", cred) {
				t.Errorf("a session is shown a rule")
			}
		}
	}
}
