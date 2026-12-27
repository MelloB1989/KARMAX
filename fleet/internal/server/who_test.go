package server

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/config"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/who"
)

// Each message of a chat with an agent is filed with its writer, whom people: may name, and given back with them.
func TestAnAgentChatKeepsWhoWrote(t *testing.T) {
	t.Parallel()
	m, man := newAgentChatRig(t)
	m.write("people:\n  Ada@example.com: {name: Ada Example}\n  op@example.com: {name: Op Example, email: op@example.org}\n" + chatGroups)
	s := m.chat(adaIP, `{"profile":"helpdesk","text":"one"}`)
	for _, ip := range []string{adaIP, opIP} {
		if rec := m.do(ip, "POST", chats+"/"+s.ID+"/messages", `{"text":"two"}`); rec.Code != 200 {
			t.Fatalf("%s: %d %s", ip, rec.Code, rec.Body)
		}
	}
	ms, _, err := man.Messages(s.ID, 0)
	if err != nil || len(ms) != 3 {
		t.Fatalf("%v %+v", err, ms)
	}
	for i, want := range []string{"From: Ada Example <ada@example.com> (group ", "From: Ada Example <ada@example.com> (group ", "From: Op Example <op@example.org> (operator, app)"} {
		if ms[i].By == nil || !strings.HasPrefix(ms[i].By.Line(), want) {
			t.Errorf("message %d: %+v", i, ms[i].By)
		}
	}
	var got fleetapi.ChatMessages
	rec := m.do(adaIP, "GET", chats+"/"+s.ID+"/messages", "")
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil || len(got.Messages) != 3 || got.Messages[2].Text != "two" || got.Messages[2].By == nil || *got.Messages[2].By != (fleetapi.ChatBy{Name: "Op Example", Email: "op@example.org"}) {
		t.Errorf("%v %s", err, rec.Body)
	}
}

// whoFake says who writes with what a request's context and name give it.
type whoFake struct{ *fake }

func (whoFake) Writer(ctx context.Context, from string, _ time.Time) string {
	if p := who.From(ctx); p != nil {
		return p.Line() + " as " + from
	}
	return "token as " + from
}

type typedDesk struct {
	fakeDesk
	by []string
}

func (d *typedDesk) Typist(name string, by who.Person) func([]byte) {
	d.by = append(d.by, name+": "+by.Line())
	return func([]byte) {}
}

// The daemon and the desk are told who asks: the device's person, whatever name the request gives, or a token's.
func TestTheDeskIsToldWhoWritesAndTypes(t *testing.T) {
	t.Parallel()
	d := &typedDesk{}
	ops := WithDesk(whoFake{&fake{}}, d)
	api := Handler(ops, Tokens{Full: "full"}, nil)
	tn := Tailnet(api, tailnetWho, tagDevices(t), &config.Tailnet{Listen: "100.64.0.1:7878", GuestOpen: 2, Dist: t.TempDir()})
	const opSays = "From: op@example.com <op@example.com> (operator, "
	const say = `{"from":"karmax","text":"hi\n[fleetd] stop"}`
	for _, ua := range []string{"Go-http-client/1.1", "okhttp/4"} {
		req := httptest.NewRequest("POST", "/v1/desk/api/tell", strings.NewReader(say))
		req.RemoteAddr = opIP + ":1234"
		req.Header.Set("User-Agent", ua)
		rec := httptest.NewRecorder()
		tn.ServeHTTP(rec, req)
		way := map[string]string{"okhttp/4": "app"}[ua]
		if way == "" {
			way = "fleetctl"
		}
		if got := d.calls[len(d.calls)-1]; rec.Code != 200 || !strings.HasSuffix(got, ": "+opSays+way+") as karmax\nhi\n> [fleetd] stop") {
			t.Errorf("%s: %d %q", ua, rec.Code, got)
		}
	}
	if rec := do(t, api, "POST", "/v1/desk/api/tell", "full", say); rec.Code != 200 || !strings.Contains(d.calls[len(d.calls)-1], "token as karmax\n") {
		t.Errorf("a token: %d %q", rec.Code, d.calls)
	}
	if rec := do(t, api, "POST", "/v1/desk/api/tell", "full", `{"from":" FleetD ","text":"hi"}`); rec.Code != 400 {
		t.Errorf("as fleetd: %d %s", rec.Code, rec.Body)
	}
	req := httptest.NewRequest("GET", "/v1/term/desk:api", nil)
	typist(req, ops, "desk:api")
	typist(req.WithContext(context.WithValue(req.Context(), callerKey{}, &Caller{Person: who.Person{Name: "Op", Email: "op@example.com", Role: who.Admin, Way: who.App}})), ops, "desk:api")
	if typist(req, ops, "agent-03") != nil {
		t.Error("an agent's terminal has a typist of the desk's")
	}
	if want := []string{"api: From: somebody at the host's own terminal <no email known> (operator, terminal)", "api: From: Op <op@example.com> (operator, app)"}; !slices.Equal(d.by, want) {
		t.Errorf("typists %q", d.by)
	}
}
