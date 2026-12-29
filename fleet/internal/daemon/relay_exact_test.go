package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/agent"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
	"github.com/MelloB1989/karmax/fleet/internal/reconcile"
	"github.com/MelloB1989/karmax/fleet/internal/target"
)

const similar = "Karmax orchestrator work continuation"

// machine is the orchestrator's machine to a real agent.Agent: the sessions
// on it, and a relay's model, which messages the session it was asked for or,
// when there is none (or it is stubborn), the first one there.
type machine struct {
	mu       sync.Mutex
	sessions []string
	stubborn bool
	models   int      // model calls
	got      []string // "receiver: prompt", in the order they landed
}

var (
	askedFor = regexp.MustCompile(`session named "([^"]*)"`)
	givenTo  = regexp.MustCompile(`(?s)\n\n<message-[A-Z2-7]+>\n(.*)\n</message-`)
)

func (m *machine) Run(_ context.Context, argv []string, stdin io.Reader) ([]byte, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !slices.Contains(argv, "-p") {
		rows := make([]map[string]any, len(m.sessions))
		for i, s := range m.sessions {
			rows[i] = map[string]any{"pid": i + 1, "kind": "interactive", "name": s}
		}
		return json.Marshal(rows)
	}
	m.models++
	b, _ := io.ReadAll(stdin)
	to := askedFor.FindStringSubmatch(string(b))[1]
	if !slices.Contains(m.sessions, to) || m.stubborn {
		to = m.sessions[0]
	}
	m.got = append(m.got, to+": "+string(b))
	words, _ := json.Marshal(givenTo.FindStringSubmatch(string(b))[1]) // it sends what it was given
	return []byte(fmt.Sprintf(`{"type":"assistant","message":{"content":[{"type":"tool_use","id":"t","name":"SendMessage","input":{"to":%q,"message":%s}}]}}
{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"t","content":"{\"success\":true}"}]}}
`, to, words)), nil
}

func (m *machine) set(sessions ...string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.sessions = sessions
}

// landed is which of the texts reached a session, in order, each as often as it did.
func (m *machine) landed(texts ...string) (out []string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, g := range m.got {
		for _, t := range texts {
			if strings.Contains(g, t) {
				out = append(out, t)
			}
		}
	}
	return out
}

func (m *machine) calls() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.models
}

type machineBox struct {
	*box
	a *agent.Agent
}

func (b machineBox) Relay(ctx context.Context, to, from, text string) error {
	return b.a.Relay(ctx, to, from, text)
}

// onMachine puts the fleet's orchestrator on a machine with these sessions.
func onMachine(f *Fleet, sessions ...string) *machine {
	m := &machine{sessions: sessions}
	inner := f.box
	f.box = func(name string) Box {
		if name != "karmax" {
			return inner(name)
		}
		return machineBox{inner(name).(*box), &agent.Agent{Name: name, C: target.Container{Exec: []string{"docker"}, Name: name, Runner: m}}}
	}
	return m
}

func resent(t *testing.T, f *Fleet, name string) (out []map[string]any) {
	t.Helper()
	evs, err := f.db.Events(name, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range evs {
		if e.Kind == "fleet.resent" {
			var d map[string]any
			_ = json.Unmarshal([]byte(e.Detail), &d)
			out = append(out, d)
		}
	}
	return out
}

// For 3.5 days fleetd sent one message to a session of a similar name every
// five minutes, a model call each, with nine others stuck behind it.
func TestMessagesToANameNobodyHasWaitWithoutAModelCallAndArriveInOrder(t *testing.T) {
	t.Parallel()
	f, _, _ := newFleet(t)
	m := onMachine(f, similar)
	ctx := context.Background()
	for i, text := range []string{"first", "second", "third"} {
		if err := f.send(ctx, fleetdAgent, "karmax", text, "", t0.Add(time.Duration(i)*time.Second)); err == nil {
			t.Fatalf("%s: sent", text)
		}
	}
	at := t0
	for range 40 {
		at = at.Add(10 * time.Minute)
		f.Tick(ctx, at)
	}
	if n := m.calls(); n != 0 {
		t.Errorf("%d model calls for a name nobody has", n)
	}
	if got := m.landed("first", "second", "third"); len(got) != 0 {
		t.Fatalf("%q went to %q", got, similar)
	}
	m.set(similar, "karmax")
	for range 3 {
		at = at.Add(10 * time.Minute)
		f.Tick(ctx, at)
	}
	if got := m.landed("first", "second", "third"); !slices.Equal(got, []string{"first", "second", "third"}) {
		t.Fatalf("landed %q", got)
	}
}

// escalatedTo files a question under T1 and escalates it to an orchestrator
// whose session is not there.
func escalatedTo(t *testing.T, f *Fleet) (*machine, time.Time) {
	t.Helper()
	m := onMachine(f, similar)
	runT1(t, f, "operator")
	if err := f.db.AddRelay(ledger.Relay{From: "agent-01", To: "operator", Task: "T1", Kind: ledger.KindQuestion, Text: "which one?", At: t0, Delivered: true}); err != nil {
		t.Fatal(err)
	}
	at := t0.Add(f.cfg.Thresholds.QuestionEscalate)
	f.escalate(context.Background(), at)
	if qs, _ := f.db.Unanswered(); len(qs) != 1 || qs[0].Escalated.IsZero() {
		t.Fatalf("questions = %+v: want one, escalated and still unanswered", qs)
	}
	if p, _ := f.db.Pending("karmax", time.Time{}); len(p) != 1 {
		t.Fatalf("pending = %+v: want the escalation", p)
	}
	return m, at
}

// arrives lets the orchestrator's session appear and says what reaches it.
func arrives(f *Fleet, m *machine, at time.Time) []string {
	m.set("karmax")
	f.resend(context.Background(), "karmax", f.box("karmax"), at.Add(time.Hour))
	return m.landed("which one?")
}

func TestAHeldEscalationEndsWithItsQuestionOrItsTask(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		end  func(*Fleet, time.Time) error
		want int
	}{
		"nobody answered": {func(*Fleet, time.Time) error { return nil }, 1},
		"answered": {func(f *Fleet, at time.Time) error {
			_, err := f.Answer(context.Background(), "T1", "operator", "this one", at)
			return err
		}, 0},
		"the task closed": {func(f *Fleet, at time.Time) error { return f.db.CloseTask("T1", at, "done", "", "") }, 0},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f, _ := newPool(t)
			m, at := escalatedTo(t, f)
			if err := tc.end(f, at.Add(time.Minute)); err != nil {
				t.Fatal(err)
			}
			if got := arrives(f, m, at); len(got) != tc.want {
				t.Fatalf("the escalation arrived %d times, want %d", len(got), tc.want)
			}
		})
	}
}

// Its question may be answered while the messages before it are on their way.
func TestAnEscalationAnsweredDuringTheFlushIsNotSent(t *testing.T) {
	t.Parallel()
	f, _, _ := newFleet(t)
	ctx := context.Background()
	b := f.box("karmax").(*box)
	_ = f.db.OpenTask("T1", "agent-03", "operator", t0)
	b.relayErr = fmt.Errorf("relay to karmax: not delivered: busy")
	_ = f.send(ctx, fleetdAgent, "karmax", "before it", "", t0)
	_ = f.db.AddRelay(ledger.Relay{From: "agent-03", To: "operator", Task: "T1", Kind: ledger.KindQuestion, Text: "which one?", At: t0, Delivered: true})
	at := t0.Add(f.cfg.Thresholds.QuestionEscalate)
	f.escalate(ctx, at)
	b.mu.Lock()
	b.relayErr, b.calls = nil, nil
	b.mu.Unlock()
	b.onRelay = func() {
		_ = f.db.AddRelay(ledger.Relay{From: "operator", To: "agent-03", Task: "T1", Kind: ledger.KindAnswer, Text: "this one", At: at, Delivered: true})
	}
	f.resend(ctx, "karmax", b, at.Add(time.Hour))
	if got := relaysTo(b); len(got) != 1 || !strings.Contains(got[0], "before it") {
		t.Fatalf("relays = %q", got)
	}
}

// The alert for a question nobody answers does not wait for the orchestrator.
func TestAHeldEscalationStillAlertsOnce(t *testing.T) {
	t.Parallel()
	f, _ := newPool(t)
	o := &outbox{}
	f.notify = o
	f.cfg.Notifications.AgentQuestions = "people"
	m, at := escalatedTo(t, f)
	for i := range 4 {
		f.escalate(context.Background(), at.Add(time.Duration(i+1)*f.cfg.Thresholds.QuestionEscalate))
	}
	if len(o.alerts) != 1 || !strings.Contains(o.alerts[0], "which one?") {
		t.Fatalf("alerts = %q", o.alerts)
	}
	if got := arrives(f, m, at.Add(5*time.Hour)); len(got) != 1 {
		t.Fatalf("the escalation arrived %d times", len(got))
	}
}

func TestAResentMessagesEventSaysWhyItFailed(t *testing.T) {
	t.Parallel()
	f, _, _ := newFleet(t)
	m := onMachine(f, similar)
	_ = f.send(context.Background(), fleetdAgent, "karmax", "disk full", "", t0)
	f.Tick(context.Background(), t0.Add(10*time.Minute))
	m.set("karmax")
	f.Tick(context.Background(), t0.Add(30*time.Minute))
	evs := resent(t, f, "karmax")
	if len(evs) != 2 {
		t.Fatalf("events = %v", evs)
	}
	if why, _ := evs[0]["error"].(string); evs[0]["delivered"] != false || !strings.Contains(why, "no session has this name") {
		t.Errorf("the failure: %v", evs[0])
	}
	if _, has := evs[1]["error"]; evs[1]["delivered"] != true || has {
		t.Errorf("the delivery: %v", evs[1])
	}
}

func TestTheHeldNoticeSaysWhyAndHowManyWait(t *testing.T) {
	t.Parallel()
	f, _, out := newFleet(t)
	onMachine(f, similar)
	ctx := context.Background()
	_ = f.send(ctx, fleetdAgent, "karmax", "one", "", t0)
	_ = f.send(ctx, fleetdAgent, "karmax", "two", "", t0.Add(30*time.Minute))
	f.alertHeld(ctx, t0.Add(f.cfg.Thresholds.HeldAlertAfter+time.Minute))
	if len(out.alerts) != 1 {
		t.Fatalf("alerts = %q", out.alerts)
	}
	for _, want := range []string{"to karmax", "no session has this name", "2 messages wait for karmax"} {
		if !strings.Contains(out.alerts[0], want) {
			t.Errorf("the notice lacks %q: %s", want, out.alerts[0])
		}
	}
}

// A message that did land in another session is not sent again, where it
// would land there again; you are told, and what comes after it goes on.
func TestAMessageThatWentToTheWrongSessionIsNotSentAgain(t *testing.T) {
	t.Parallel()
	f, boxes, out := newFleet(t)
	f.cfg.Notifications.AgentQuestions = "people"
	m := onMachine(f, similar, "karmax")
	m.stubborn = true
	ctx := context.Background()
	boxes["agent-03"].obs.Outbox = []reconcile.Outboxed{{File: "1-1.json", From: "agent-03", To: "karmax", Text: "astray", At: t0}}
	at := t0
	for range 5 {
		at = at.Add(10 * time.Minute)
		f.Tick(ctx, at)
		if slices.Contains(boxes["agent-03"].snapshotCalls(), "ackoutbox 1-1.json") {
			boxes["agent-03"].obs.Outbox = nil
		}
	}
	if got := m.landed("astray"); len(got) != 1 {
		t.Fatalf("it landed in the wrong session %d times", len(got))
	}
	if len(out.alerts) != 1 || !strings.Contains(out.alerts[0], similar) {
		t.Fatalf("alerts = %q", out.alerts)
	}
	// The same for one that was held first, with another behind it.
	m.set(similar)
	_ = f.send(ctx, fleetdAgent, "karmax", "held astray", "", at)
	_ = f.send(ctx, fleetdAgent, "karmax", "held after", "", at)
	m.set(similar, "karmax")
	for range 5 {
		at = at.Add(10 * time.Minute)
		f.Tick(ctx, at)
	}
	if got := m.landed("held astray", "held after"); !slices.Equal(got, []string{"held astray", "held after"}) {
		t.Fatalf("landed %q", got)
	}
}
