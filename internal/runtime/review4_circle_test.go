package runtime

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/circle"
	"github.com/MelloB1989/karmax/internal/memory"
	"github.com/MelloB1989/karmax/internal/sources"
	"github.com/MelloB1989/karmax/internal/sources/gchat"
	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/internal/tracker"
	"github.com/MelloB1989/karmax/internal/webhook"
	"github.com/MelloB1989/karmax/pkg/loopkit"
	"go.uber.org/zap"
)

// review4Resume runs a loop that waits, wakes it, and returns the circle its
// model calls have before the wait and after it.
func review4Resume(t *testing.T, first loopkit.Trigger, wait time.Duration, wake func(rt *KarmaxRuntime)) (before, after circle.Circle) {
	t.Helper()
	gateOn(t)
	rt := loopRuntime(t)
	seen := make(chan circle.Circle, 4)
	l := loopkit.Loop{Name: "l", Run: func(ctx context.Context, kit loopkit.Kit) error {
		c, _ := circle.From(kit.(*loopKit).whose(ctx))
		seen <- c
		_, err := kit.Await(ctx, "w", loopkit.AwaitSpec{Event: "deploy.done", Timeout: wait})
		return err
	}}
	rt.loopkitLoops = map[string]loopkit.Loop{"l": l}
	rt.runLoopDurable(t.Context(), l, first, 1)
	before = <-seen
	wake(rt)
	select {
	case after = <-seen:
	case <-time.After(10 * time.Second):
		t.Fatal("the run was not resumed")
	}
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		if ok, err := rt.store.AcquireLoopLease("l", "review4", time.Minute); err == nil && ok {
			break // the resumed run has ended
		}
	}
	return before, after
}

// Review 4: a stranger's message starts a run that waits; whatever wakes it
// decides whose the rest is, though its steps replay the stranger's words.
func TestReview4AStrangersRunIsNotTheOperatorsAfterItsWait(t *testing.T) {
	before, after := review4Resume(t, review2Kit(nil, friend).trigger, time.Hour, func(rt *KarmaxRuntime) {
		rt.resolveWaiters(t.Context(), "evt-1", "deploy.done", map[string]any{
			"_webhook": "deploys", bus.PayloadSenderVerified: true}) // a signed webhook of the operator's
	})
	if before.Own() {
		t.Fatalf("the first half is %q", before.Kind)
	}
	if after.Own() {
		t.Errorf("a run of %s goes on in the operator's circle", before.Key())
	}
}

// Review 4: the operator's own scheduled run whose wait ran out goes on as
// nobody's, so every model call after the wait is refused.
func TestReview4TheOperatorsRunIsStillTheirsAfterATimeout(t *testing.T) {
	before, after := review4Resume(t, loopkit.Trigger{Kind: loopkit.TriggerSchedule}, time.Millisecond, func(rt *KarmaxRuntime) {
		time.Sleep(20 * time.Millisecond)
		rt.sweepWaiters(t.Context())
	})
	if !before.Own() {
		t.Fatalf("the first half is %q", before.Kind)
	}
	if !after.Own() {
		t.Errorf("after its wait ran out the operator's run is %q: it can ask no model", after.Kind)
	}
}

// Review 4: webhook/custom.go merges the body into the payload, eventTrigger
// lets the payload's event_kind win, and a timer's memory_source is believed:
// the poster to an endpoint without a secret reads memory as the operator.
func TestReview4AnUnsignedWebhookBodyIsNotTheOperatorsMemory(t *testing.T) {
	gateOn(t)
	db, err := store.New(filepath.Join(t.TempDir(), "t.db"), zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.SaveWebhookEndpoint(store.WebhookEndpoint{Slug: "form", EventKind: "form.sent", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	b := bus.NewLog(db, "", zap.NewNop())
	seen := make(chan bus.Event, 1)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	b.Consume(ctx, "review4", []bus.EventKind{"form.sent"}, func(_ context.Context, e bus.Event) error { seen <- e; return nil })
	mux := http.NewServeMux()
	webhook.NewCustomDispatcher(db, b, zap.NewNop()).Mount(func(p string, h http.HandlerFunc) { mux.HandleFunc(p, h) })
	mux.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("POST", webhook.CustomPrefix+"form",
		strings.NewReader(`{"event_kind":"timer.fired","memory_source":"{\"operator\":true}"}`)))
	select {
	case evt := <-seen:
		k := &loopKit{rt: &KarmaxRuntime{log: zap.NewNop()}, loopName: "recipe:form", trigger: eventTrigger(evt)}
		if k.source().Asker().Operator {
			t.Error("the poster of an unsigned body recalls memory as the operator")
		}
		if k.circle().Own() {
			t.Error("and is the operator's circle")
		}
	case <-time.After(10 * time.Second):
		t.Fatal("no event")
	}
}

// Review 4: tracker webhooks are checked against the operator's secret and say
// so, but their kind is on no list: the turn is nobody's and is not answered.
func TestReview4ASignedTrackerWebhookIsTheOperators(t *testing.T) {
	gateOn(t) // an event says its cause only with people on
	db, err := store.New(filepath.Join(t.TempDir(), "t.db"), zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	b := bus.NewLog(db, "", zap.NewNop())
	seen := make(chan bus.Event, 1)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	b.Consume(ctx, "review4", []bus.EventKind{tracker.EventKind}, func(_ context.Context, e bus.Event) error { seen <- e; return nil })
	h := tracker.New(tracker.Config{Source: tracker.Jira, Secret: "s", AgentID: "nexus"}, b, zap.NewNop())
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("POST", "/t?token=s", strings.NewReader(
		`{"webhookEvent":"jira:issue_updated","issue":{"key":"P-1","fields":{"summary":"x"}}}`)))
	select {
	case evt := <-seen:
		if c := circle.OfEvent(evt, circle.Heard{Source: memory.SourceOf(evt)}); !c.Own() {
			t.Errorf("signed with the operator's secret, and %q: no turn answers it", c.Kind)
		}
	case <-time.After(10 * time.Second):
		t.Fatalf("no event: %d %s", w.Code, w.Body)
	}
}

// Review 4: with a loop that answers Chat messages the source publishes them as
// gchat.message; the same message as webhook.fired has its chat's circle.
func TestReview4AChatMessageForAResponderLoopHasItsChatsCircle(t *testing.T) {
	gateOn(t)
	evt := sources.Event{Source: gchat.SourceName, Account: "a@example.com", Type: "message", Key: "k", Audience: "dm",
		Conversation: bus.Conversation{Channel: "gchat", ID: "a@example.com/spaces/X"}}.BusEvent("nexus")
	of := func(e bus.Event) circle.Circle {
		return (&loopKit{rt: &KarmaxRuntime{log: zap.NewNop()}, loopName: "l", trigger: eventTrigger(e)}).circle()
	}
	want := of(evt)
	evt.Kind = gchatMessageKind
	if got := of(evt); got.Kind == circle.Unknown || !got.Same(want) {
		t.Errorf("the responder loop runs for %q, not %q: it can ask no model", got.Kind, want.Key())
	}
}

// Review 4: with the switch off a loop's Gateway and Summarize calls now name
// the chat behind the run (they go through whose); the base passed ctx as it was.
func TestReview4WithTheSwitchOffAGatewayCallIsAsBefore(t *testing.T) {
	circle.SetGate(false, nil)
	k := review2Kit(&KarmaxRuntime{log: zap.NewNop()}, friend)
	if s := memory.SourceFrom(k.whose(context.Background())); s.Known() {
		t.Errorf("the call now says it is from %q", s.Conversation)
	}
}
