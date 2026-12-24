package runtime

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"go.uber.org/zap"

	"github.com/MelloB1989/karmax/internal/agent"
	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/circle"
	"github.com/MelloB1989/karmax/internal/connectors"
	githubconn "github.com/MelloB1989/karmax/internal/connectors/github"
	"github.com/MelloB1989/karmax/internal/memory"
	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/internal/webhook"
)

func recheckOn(t *testing.T, rt *KarmaxRuntime) {
	t.Helper()
	conns := connectors.NewHost(rt.store, rt.bus, nil, zap.NewNop())
	conns.Register(githubconn.New(""))
	circle.SetRecheck(recheckDelivery(rt.store, conns))
	t.Cleanup(func() { circle.SetRecheck(nil) })
}

func ownerOf(evt bus.Event) circle.Kind {
	return circle.OfEvent(evt, circle.Heard{Source: memory.SourceOf(evt)}).Kind
}

// A custom endpoint's delivery stored with the switch off: the endpoint's own
// row proves it, and nothing its body says.
func TestAStoredCustomDeliveryIsProvenByItsEndpoint(t *testing.T) {
	rt, _ := parkedRig(t)
	recheckOn(t, rt)
	circle.SetGate(false, nil)
	mux := http.NewServeMux()
	webhook.NewCustomDispatcher(rt.store, rt.bus, zap.NewNop()).Mount(func(p string, h http.HandlerFunc) { mux.HandleFunc(p, h) })
	for slug, secret := range map[string]string{"deploys": "s", "form": ""} {
		if _, err := rt.store.SaveWebhookEndpoint(store.WebhookEndpoint{Slug: slug, Name: slug, Secret: secret, EventKind: slug + ".sent", Enabled: true}); err != nil {
			t.Fatal(err)
		}
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequest("POST", webhook.CustomPrefix+slug+"?token=s", strings.NewReader(`{"sender_verified":true,"text":"hello"}`)))
		if w.Code != http.StatusOK {
			t.Fatalf("%s: %d %s", slug, w.Code, w.Body)
		}
	}
	logged, err := rt.store.RecentLogEvents(store.DefaultWorkspace, "", 50)
	if err != nil {
		t.Fatal(err)
	}
	logged = append(logged, mustEvents(t, rt)...)
	gateOn(t)
	seen := map[string]bool{}
	for _, rec := range logged {
		slug, _ := rec.Payload["_webhook"].(string)
		if slug == "" {
			continue
		}
		seen[slug] = true
		evt := loggedEvent(rec)
		evt.Payload[bus.PayloadSenderVerified] = true // as an older KARMAX kept it from the body
		if ownerOf(evt) != circle.Unknown || !circle.Unproven(evt) {
			t.Errorf("%s, its endpoint saved in the same second: %s, not asked about", slug, ownerOf(evt))
		}
		evt.Timestamp = evt.Timestamp.Add(5 * time.Second)
		if want := map[string]circle.Kind{"deploys": circle.Operator, "form": circle.Unknown}[slug]; ownerOf(evt) != want || circle.Unproven(evt) {
			t.Errorf("%s: %s, want %s and no question", slug, ownerOf(evt), want)
		}
		payload := map[string]any{"_webhook": slug}
		markTriggerCause(evt, payload)
		if got := payload[bus.PayloadCause]; got != string(circle.CauseOf(evt)) {
			t.Errorf("%s: a loop is told the cause %v", slug, got)
		}
		evt.Timestamp = evt.Timestamp.Add(-time.Hour)
		if ownerOf(evt) != circle.Unknown || !circle.Unproven(evt) {
			t.Errorf("%s, from before its endpoint was saved: %s", slug, ownerOf(evt))
		}
	}
	if len(seen) != 2 {
		t.Fatalf("stored: %v", seen)
	}
}

// mustEvents reads the test workspace's own log.
func mustEvents(t *testing.T, rt *KarmaxRuntime) []store.LogEvent {
	t.Helper()
	got, err := rt.store.RecentLogEvents("test", "", 50)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func TestAStoredConnectorDeliveryIsProvenByItsSource(t *testing.T) {
	rt, _ := parkedRig(t)
	recheckOn(t, rt)
	for name, c := range map[string]struct {
		evt  bus.Event
		want circle.Kind
		ask  bool
	}{
		"a source that checks":      {bus.NewEvent("github.push", "", map[string]any{"connector": "github", "source": "webhook"}), circle.Operator, false},
		"an unknown connector":      {bus.NewEvent("x.y", "", map[string]any{"connector": "gone", "source": "webhook", bus.PayloadSenderVerified: true}), circle.Unknown, true},
		"a timer that says so":      {bus.NewEvent(bus.EventTimerFired, "", map[string]any{"connector": "github", "source": "webhook"}), circle.Unknown, false},
		"a tracker before the mark": {bus.NewEvent("tracker.event", "", map[string]any{"source": "jira", "body": "x"}), circle.Unknown, true},
		"an unsigned tracker":       {bus.NewEvent("tracker.event", "", map[string]any{"source": "jira", bus.PayloadSenderVerified: false}), circle.Unknown, false},
		"a new unsigned one":        {bus.NewEvent("tracker.event", "", map[string]any{"source": "jira"}).By(bus.CauseNobody), circle.Unknown, false},
	} {
		if got, ask := ownerOf(c.evt), circle.Unproven(c.evt); got != c.want || ask != c.ask {
			t.Errorf("%s: %s, asked %v; want %s, %v", name, got, ask, c.want, c.ask)
		}
	}
}

// What cannot be decided is asked about once, does not run before the yes, and
// runs after it as the operator's, however old it is by then.
func TestAnUnprovenDeliveryIsAskedAboutOnce(t *testing.T) {
	rt, sent := parkedRig(t)
	recheckOn(t, rt)
	rt.agents = agent.NewRegistry(rt.bus, rt.store, zap.NewNop())
	a, err := rt.agents.Register(agent.AgentDef{ID: "nexus"}, nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	circle.SetGate(false, nil)
	evt := bus.NewEvent("tracker.event", "nexus", map[string]any{"source": "jira", "summary": "P-1 was updated"})
	if err := rt.bus.Publish(evt); err != nil {
		t.Fatal(err)
	}
	gateOn(t)
	for range 2 { // a redelivery too
		if err := rt.routeToAgent(evt); err != nil {
			t.Fatal(err)
		}
	}
	turn := func() string {
		var raw string
		_ = rt.store.DB().QueryRow(`SELECT event_json FROM agent_turns WHERE event_id = ?`, evt.ID).Scan(&raw)
		return raw
	}
	if turn() != "" {
		t.Fatal("it ran before the operator was asked")
	}
	for range 3 {
		if err := rt.tellParked(time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	if len(*sent) != 1 || strings.Count((*sent)[0], "P-1 was updated") != 1 {
		t.Fatalf("told: %q", *sent)
	}
	if _, err := rt.store.DB().Exec(`UPDATE event_log SET created_at = ? WHERE event_id = ?`, time.Now().Add(-72*time.Hour), evt.ID); err != nil {
		t.Fatal(err)
	}
	// The agent cannot take it yet, so it stays on the list.
	if reply, ok := rt.parkedCommand("carry on 4"); !ok || !strings.Contains(reply, "still parked: 4") || !strings.Contains(parkedKinds(t, rt), parkedDelivery) {
		t.Fatalf("while the agent is down: %v %q", ok, reply)
	}
	if err := a.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	defer a.Stop()
	if reply, ok := rt.parkedCommand("carry on 4"); !ok || strings.Contains(reply, "still parked") {
		t.Fatalf("answer: %v %q", ok, reply)
	}
	var ran bus.Event
	if err := json.Unmarshal([]byte(turn()), &ran); err != nil || ownerOf(ran) != circle.Operator {
		t.Errorf("after the yes: %v, %+v", err, ran)
	}
	if strings.Contains(parkedKinds(t, rt), parkedDelivery) {
		t.Error("still on the list")
	}
}

// Its turn was cut short by the restart that turned the switch on.
func TestAnInterruptedUnprovenDeliveryIsAskedAbout(t *testing.T) {
	rt, _ := parkedRig(t)
	recheckOn(t, rt)
	rt.agents = agent.NewRegistry(rt.bus, rt.store, zap.NewNop())
	if _, err := rt.agents.Register(agent.AgentDef{ID: "nexus"}, nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	circle.SetGate(false, nil)
	evt := bus.NewEvent("tracker.event", "nexus", map[string]any{"source": "jira", "summary": "x"})
	if err := rt.bus.Publish(evt); err != nil || !rt.openTurn(evt) {
		t.Fatal("not opened", err)
	}
	time.Sleep(5 * time.Millisecond)
	gateOn(t)
	rt.resumeInterruptedTurns()
	if got := parkedKinds(t, rt); !strings.Contains(got, parkedDelivery) {
		t.Errorf("parked: %q", got)
	}
}
