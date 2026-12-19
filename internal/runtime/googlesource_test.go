package runtime

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/integration"
	"github.com/MelloB1989/karmax/internal/sources"
	"github.com/MelloB1989/karmax/internal/sources/googleacct"
	"github.com/MelloB1989/karmax/internal/tools"
	"github.com/MelloB1989/karmax/pkg/connectorkit"
	"go.uber.org/zap"
)

type mapKV struct {
	mu sync.Mutex
	m  map[string]string
}

func (k *mapKV) KVGet(g, key string) (string, bool, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	v, ok := k.m[g+"\x00"+key]
	return v, ok, nil
}

func (k *mapKV) KVSet(g, key, v string, _ time.Duration) error {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.m[g+"\x00"+key] = v
	return nil
}

// googleRig is one gws login for priya@example.com whose answers the test
// sets per command.
type googleRig struct {
	mu        sync.Mutex
	answers   map[string]string // command words -> stdout
	scopes    []string          // what the login was granted
	failAuth  bool
	failWith  string // a failure that is not Google refusing the login
	failTimes int    // how many calls failWith answers; below zero is all
	published []bus.Event
	regs      map[string]integration.Integration
	g         *googleSources
}

func newGoogleRig(t *testing.T, getenv func(string) string) *googleRig {
	r := &googleRig{answers: map[string]string{}, regs: map[string]integration.Integration{}, scopes: []string{
		"https://www.googleapis.com/auth/calendar", "https://www.googleapis.com/auth/chat.messages",
		"https://www.googleapis.com/auth/gmail.modify"}}
	run := func(_ context.Context, _ []string, bin string, args ...string) ([]byte, []byte, int, error) {
		r.mu.Lock()
		defer r.mu.Unlock()
		line := bin + " " + strings.Join(args, " ")
		if strings.Contains(line, "auth list") {
			return []byte(`{"accounts":[]}`), nil, 0, nil
		}
		if strings.Contains(line, "auth status") {
			scopes, _ := json.Marshal(r.scopes)
			return []byte(`{"user":"priya@example.com","has_refresh_token":true,"scopes":` + string(scopes) + `}`), nil, 0, nil
		}
		if r.failAuth {
			return nil, []byte("invalid_grant: Token has been expired or revoked."), 2, fmt.Errorf("exit status 2")
		}
		if r.failWith != "" && r.failTimes != 0 {
			r.failTimes--
			return nil, []byte(r.failWith), 2, fmt.Errorf("exit status 2")
		}
		for words, out := range r.answers {
			match := true
			for _, w := range strings.Fields(words) {
				if !strings.Contains(line, w) {
					match = false
					break
				}
			}
			if match {
				return []byte(out), nil, 0, nil
			}
		}
		return nil, []byte("no answer for " + line), 1, fmt.Errorf("exit status 1")
	}
	host := &googleacct.Host{Gog: "gog", Gws: "gws", GwsDirs: func() []string { return []string{"/cfg/gws"} },
		HasLogin: func(string) bool { return true }, Run: run, TTL: time.Nanosecond}
	r.g = newGoogleSources(googleSourceDeps{
		Host: host, KV: &mapKV{m: map[string]string{}}, AgentID: "nexus", Loc: time.UTC, Log: zap.NewNop(), Getenv: getenv,
		Publish:  func(e bus.Event) error { r.mu.Lock(); r.published = append(r.published, e); r.mu.Unlock(); return nil },
		Register: func(in integration.Integration) { r.regs[in.Manifest().ID] = in },
	})
	return r
}

func noEnv(string) string { return "" }

func TestTheCalendarSourcePublishesWebhookEventsForEachAccount(t *testing.T) {
	r := newGoogleRig(t, noEnv)
	soon := time.Now().Add(10 * time.Minute).UTC().Format(time.RFC3339)
	end := time.Now().Add(40 * time.Minute).UTC().Format(time.RFC3339)
	r.answers["calendar events list"] = `{"items":[{"id":"e1","status":"confirmed","summary":"Investor call","start":{"dateTime":"` + soon + `"},"end":{"dateTime":"` + end + `"}}],"nextSyncToken":"s1"}`

	if err := r.g.tick(context.Background(), "gcal"); err != nil {
		t.Fatalf("tick: %v", err)
	}
	if len(r.published) != 1 {
		t.Fatalf("published %d events, want the starting-soon reminder", len(r.published))
	}
	e := r.published[0]
	if e.Kind != bus.EventWebhookFired || e.AgentID != "nexus" || e.Payload["route"] != "gcal:priya@example.com" || e.Payload["urgent"] != true {
		t.Fatalf("event %+v", e)
	}
	in, ok := r.regs["google_account:priya@example.com"]
	if !ok {
		t.Fatalf("the account's health was not registered: %v", r.regs)
	}
	if err := in.Health(context.Background(), connectorCreds()); err != nil {
		t.Errorf("a working account reports unhealthy: %v", err)
	}
}

// A signed-out account says so in health, with the command that fixes it, and
// is told once — not every tick.
func TestASignedOutAccountSurfacesInHealthOnce(t *testing.T) {
	r := newGoogleRig(t, noEnv)
	r.failAuth = true
	for i := 0; i < 3; i++ {
		if err := r.g.tick(context.Background(), "gcal"); err != nil {
			t.Fatalf("a signed-out account failed the loop itself: %v", err)
		}
	}
	in := r.regs["google_account:priya@example.com"]
	if in == nil {
		t.Fatal("no health entry for the account")
	}
	err := in.Health(context.Background(), connectorCreds())
	if err == nil || !strings.Contains(err.Error(), "gws auth login") {
		t.Fatalf("health should say what to run: %v", err)
	}
	var told int
	for _, e := range r.published {
		if e.Payload["type"] == "account.signed_out" {
			told++
			if e.Payload["urgent"] != true || !strings.Contains(fmt.Sprint(e.Payload["summary"]), "gws auth login") {
				t.Errorf("signed-out event %+v", e.Payload)
			}
		}
	}
	if told != 1 {
		t.Fatalf("told about the sign-out %d times, want once", told)
	}

	r.failAuth = false
	r.answers["calendar events list"] = `{"items":[],"nextSyncToken":"s2"}`
	if err := r.g.tick(context.Background(), "gcal"); err != nil {
		t.Fatal(err)
	}
	if err := in.Health(context.Background(), connectorCreds()); err != nil {
		t.Errorf("recovered account still unhealthy: %v", err)
	}
}

const oddAnswer = `error[api]: Request had invalid authentication credentials. { "error": { "code": 401 } }`

func signOuts(r *googleRig) (n int, title string) {
	for _, e := range r.published {
		if e.Payload["type"] == "account.signed_out" {
			n++
			title = fmt.Sprint(e.Payload["title"])
		}
	}
	return n, title
}

// One call Google answered oddly is tried again before anything is made of
// it: the 11-17 page was a single 401 after a power cut, and the login was
// fine.
func TestOneOddAnswerIsTriedAgainNotReported(t *testing.T) {
	r := newGoogleRig(t, noEnv)
	r.g.client.RetryPause = 0
	r.answers["calendar events list"] = `{"items":[],"nextSyncToken":"s1"}`
	r.failWith, r.failTimes = oddAnswer, 1
	if err := r.g.tick(context.Background(), "gcal"); err != nil {
		t.Fatal(err)
	}
	if err := r.regs["google_account:priya@example.com"].Health(context.Background(), connectorCreds()); err != nil {
		t.Fatalf("the second try worked, yet the account reads unhealthy: %v", err)
	}
	if n, _ := signOuts(r); n != 0 {
		t.Fatalf("told about a sign-out %d times for one odd answer", n)
	}
}

// A failure Google did not call a sign-out pages only once it has held for
// the confirm window, over several ticks; it then says what is known.
func TestAnUnconfirmedSignOutWaitsBeforeItPages(t *testing.T) {
	r := newGoogleRig(t, noEnv)
	r.g.client.RetryPause = 0
	now := time.Date(2026, 3, 1, 9, 0, 0, 0, time.UTC)
	r.g.now = func() time.Time { return now }
	r.failWith, r.failTimes = oddAnswer, -1

	for i := 0; i < 5; i++ { // five ticks, ten minutes: many, but not long
		if err := r.g.tick(context.Background(), "gcal"); err != nil {
			t.Fatal(err)
		}
		now = now.Add(2 * time.Minute)
	}
	if n, _ := signOuts(r); n != 0 {
		t.Fatalf("paged %d times after ten minutes of failures", n)
	}
	if err := r.regs["google_account:priya@example.com"].Health(context.Background(), connectorCreds()); err == nil {
		t.Fatal("health should already say the account cannot be reached")
	}
	now = now.Add(signOutConfirm)
	for i := 0; i < 2; i++ {
		if err := r.g.tick(context.Background(), "gcal"); err != nil {
			t.Fatal(err)
		}
	}
	n, title := signOuts(r)
	if n != 1 {
		t.Fatalf("paged %d times once the failure had held, want once", n)
	}
	if !strings.Contains(title, "has not been reachable") || strings.Contains(title, "is signed out on") {
		t.Fatalf("the page claims more than is known: %q", title)
	}
}

// A run of failures broken by one good tick starts again from nothing.
func TestAGoodTickEndsTheRunOfFailures(t *testing.T) {
	r := newGoogleRig(t, noEnv)
	r.g.client.RetryPause = 0
	now := time.Date(2026, 3, 1, 9, 0, 0, 0, time.UTC)
	r.g.now = func() time.Time { return now }
	r.answers["calendar events list"] = `{"items":[],"nextSyncToken":"s1"}`
	tick := func() {
		t.Helper()
		if err := r.g.tick(context.Background(), "gcal"); err != nil {
			t.Fatal(err)
		}
	}
	r.failWith, r.failTimes = oddAnswer, -1
	tick()
	tick()
	now = now.Add(signOutConfirm - time.Minute)
	r.failTimes = 0
	tick() // reached
	now = now.Add(2 * time.Minute)
	r.failTimes = -1
	tick()
	tick()
	tick()
	if n, _ := signOuts(r); n != 0 {
		t.Fatalf("paged %d times: the run should have restarted at the good tick", n)
	}
}

func TestPersonalAccountsAreNotAskedForChat(t *testing.T) {
	if !chatUnsupported("someone@gmail.com") || chatUnsupported("priya@example.com") {
		t.Fatal("Chat's API serves Workspace accounts only")
	}
}

func TestOffSwitchesAndTheWorkflowTheChatSourceReplaces(t *testing.T) {
	env := func(m map[string]string) func(string) string { return func(k string) string { return m[k] } }
	if cal, chat := googleSourcesOn(noEnv); !cal || !chat {
		t.Fatal("both sources are on by default")
	}
	if cal, chat := googleSourcesOn(env(map[string]string{"KARMAX_SOURCE_GCAL": "off", "KARMAX_SOURCE_GCHAT": "OFF"})); cal || chat {
		t.Fatal("off switches ignored")
	}
	if !supersededByNative("gchat-watch", nil, noEnv) {
		t.Error("the gchat-watch workflow should stand down while the native Chat source runs")
	}
	if supersededByNative("gchat-watch", nil, env(map[string]string{"KARMAX_SOURCE_GCHAT": "off"})) {
		t.Error("with the Chat source off, gchat-watch is the operator's to run")
	}
	if supersededByNative("wa-monitor", nil, noEnv) {
		t.Error("an unrelated workflow was stood down")
	}

	r := newGoogleRig(t, env(map[string]string{"KARMAX_SOURCE_GCAL": "off"}))
	var names []string
	for _, l := range r.g.loops() {
		names = append(names, l.Name)
	}
	if strings.Join(names, ",") != "gchat-source,gmail-source" {
		t.Fatalf("loops %v with the calendar source off", names)
	}
}

func TestToolsAreLentForAnAccountsOwnEvents(t *testing.T) {
	r := newGoogleRig(t, noEnv)
	rt := &KarmaxRuntime{google: r.g}
	ev := bus.NewEvent(bus.EventWebhookFired, "nexus", map[string]any{"source": "gchat", "account": "priya@example.com"})
	lent := rt.googleToolsForEvent(ev)
	if len(lent) != len(googleacct.ToolNames()) {
		t.Fatalf("lent %d tools for a gchat event", len(lent))
	}
	other := bus.NewEvent(bus.EventWebhookFired, "nexus", map[string]any{"source": "github", "account": "octo"})
	if got := rt.googleToolsForEvent(other); len(got) != 0 {
		t.Fatalf("lent Google tools to a GitHub event: %d", len(got))
	}
}

// A message sent with a lent Google tool is recorded through the recorder the
// runtime gives every acting tool.
func TestLentGoogleToolsRecordWhatTheySend(t *testing.T) {
	r := newGoogleRig(t, noEnv)
	var got []tools.SentAs
	r.g.sent = func(s tools.SentAs) { got = append(got, s) }
	r.answers["chat spaces messages create"] = `{"name":"spaces/S1/messages/m","space":{"name":"spaces/S1"}}`
	rt := &KarmaxRuntime{google: r.g}
	ev := bus.NewEvent(bus.EventWebhookFired, "nexus", map[string]any{"source": "gchat", "account": "priya@example.com"})
	var send tools.Tool
	for _, tl := range rt.googleToolsForEvent(ev) {
		if tl.Manifest().Name == "gchat.send" {
			send = tl
		}
	}
	if send == nil {
		t.Fatal("gchat.send was not lent")
	}
	res, err := send.Execute(context.Background(), map[string]any{"space": "spaces/S1", "text": "Thanks, merging now."})
	if err != nil || res.IsError {
		t.Fatalf("send: %v %+v", err, res)
	}
	if len(got) != 1 || got[0].Account != "priya@example.com" || got[0].Service != "gchat" || got[0].Text != "Thanks, merging now." {
		t.Errorf("recorded %+v", got)
	}
}

func connectorCreds() connectorkit.Credentials { return connectorkit.Credentials{} }

// A workflow that answers the Chat source's messages runs beside it instead of standing down.
func TestAChatResponderDoesNotStandDown(t *testing.T) {
	if supersededByNative("gchat-watch", []string{string(gchatMessageKind)}, noEnv) {
		t.Error("an event-driven gchat-watch stood down; nothing would answer Chat")
	}
	if !supersededByNative("gchat-watch", []string{"comms.message"}, noEnv) {
		t.Error("a gchat-watch that does not listen on Chat messages should still stand down")
	}
}

// One owner per Chat message: the agent while no loop answers them, the loop once one does.
func TestChatMessagesGoToTheLoopThatAnswersThem(t *testing.T) {
	r := newGoogleRig(t, noEnv)
	at := time.Now()
	dm := sources.Event{Source: "gchat", Account: "priya@example.com", Type: "dm", Key: "k1", At: at}
	if err := r.g.emit(dm); err != nil {
		t.Fatal(err)
	}
	if got := r.published[0].Kind; got != bus.EventWebhookFired {
		t.Fatalf("with no responder loaded the DM went out as %s, want the agent's webhook.fired", got)
	}

	r.g.listens = func(k bus.EventKind) bool { return k == gchatMessageKind }
	for _, e := range []sources.Event{
		dm,
		{Source: "gchat", Account: "priya@example.com", Type: "account.signed_out", Key: "k2", At: at},
		{Source: "github", Account: "octo", Type: "review_requested", Key: "k3", At: at},
	} {
		if err := r.g.emit(e); err != nil {
			t.Fatal(err)
		}
	}
	got := r.published[1:]
	if got[0].Kind != gchatMessageKind {
		t.Errorf("with a responder loaded the DM went out as %s, want %s", got[0].Kind, gchatMessageKind)
	}
	for _, k := range agentRoutedKinds {
		if k == gchatMessageKind {
			t.Error("the responder's kind is also routed to the agent: the DM would be answered twice")
		}
	}
	if got[1].Kind != bus.EventWebhookFired {
		t.Errorf("a signed-out account went to the loop (%s); the agent tells the operator about those", got[1].Kind)
	}
	if got[2].Kind != bus.EventWebhookFired {
		t.Errorf("another source's event was taken from the agent (%s)", got[2].Kind)
	}
}
