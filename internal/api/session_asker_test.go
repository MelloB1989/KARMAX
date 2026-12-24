package api

import (
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/memory"
	"github.com/MelloB1989/karmax/internal/sessiontoken"
	"github.com/MelloB1989/karmax/internal/store"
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
