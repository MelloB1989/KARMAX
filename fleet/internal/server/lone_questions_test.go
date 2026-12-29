package server

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/config"
	"github.com/MelloB1989/karmax/fleet/internal/daemon"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
	"github.com/MelloB1989/karmax/fleet/internal/notify"
	"github.com/MelloB1989/karmax/fleet/internal/reconcile"
)

// blindBox is an agent's container that runs and shows nothing: a tick decides nothing about it.
type blindBox struct{ steerBox }

func (blindBox) Observe(_ context.Context, now time.Time) (reconcile.Obs, error) {
	return reconcile.Obs{Now: now, ContainerUp: true}, errors.New("not looked at")
}

// The day of 33 questions in a fleet without an orchestrator: its giver is there and answers every third.
func TestADayOfQuestionsWithoutAnOrchestratorStaysWithItsGiver(t *testing.T) {
	const agents = 33
	yaml := strings.Replace(gatewayYAML, "orchestrator: {host: kali, token_env: O}", "orchestrator: {none: true}", 1)
	for i := range agents {
		yaml = strings.Replace(yaml, "agents:\n", fmt.Sprintf("agents:\n  agent-%d: {host: kali, token_env: T%d}\n", 100+i, 100+i), 1)
	}
	m := newNotifyRig(t)
	m.ok(opIP, "POST", fleetapi.PathNotifyDevices, `{"token":"ExponentPushToken[op-12345678]","platform":"ios","version":"1.0"}`, nil)
	cfg, err := config.Parse([]byte(yaml))
	if err != nil {
		t.Fatal(err)
	}
	box := blindBox{steerBox{&orchBox{}, &boxFake{files: map[string]string{}, grew: make(chan struct{})}}}
	fleet, err := daemon.New(cfg, m.db, func(string) daemon.Box { return box }, nil, m.told)
	if err != nil {
		t.Fatal(err)
	}
	ctx, now := context.Background(), time.Now()
	for i := range agents {
		name := fmt.Sprintf("agent-%d", 100+i)
		if err := fleet.Assign(ctx, name, "T-"+name, "cc-1", "Do it.", now); err != nil {
			t.Fatal(err)
		}
		if err := fleet.TellKind(ctx, name, "cc-1", "which till? "+name, ledger.KindQuestion, now); err != nil {
			t.Fatal(err)
		}
		if i%3 == 0 {
			if _, err := fleet.Answer(ctx, "T-"+name, "cc-1", "The left one.", now.Add(time.Minute)); err != nil {
				t.Fatal(err)
			}
		}
	}
	push := m.notes.svc.Push
	m.notes = WithNotify(WithAccess(steerFleet{fleet}, m.notes.groups), &notify.Service{DB: m.db, Push: push}, m.notes.groups)
	for at := now; at.Before(now.Add(24 * time.Hour)); at = at.Add(30 * time.Minute) {
		if err := m.db.SawSession("cc-1", at); err != nil { // its wait goes on
			t.Fatal(err)
		}
		fleet.Tick(ctx, at)
		if err := (&Notices{N: m.notes, Of: fleet, Log: t.Logf}).Look(ctx, at); err != nil {
			t.Fatal(err)
		}
		q := &Requests{N: m.notes, Tell: fleet, Questions: fleet, Log: t.Logf, Now: func() time.Time { return at }}
		if err := q.Step(ctx); err != nil {
			t.Fatal(err)
		}
		m.notes.svc.Step(ctx, at)
	}
	if o, a, b := m.kinds(opIP), m.kinds(adaIP), m.kinds(bobIP); o+a+b != "" {
		t.Fatalf("people were told: %q %q %q", o, a, b)
	}
	if p := m.pushes.take(); len(p) != 0 {
		t.Fatalf("pushed: %+v", p)
	}
	in, err := fleet.InboxOf("cc-1", 0)
	if err != nil {
		t.Fatal(err)
	}
	for i := range agents {
		name, n, want := fmt.Sprintf("agent-%d", 100+i), 0, 8 // at once, and seven times that nobody else will (no look falls on half the window)
		if i%3 == 0 {
			want = 1
		}
		for _, r := range in {
			if strings.Contains(r.Text, "which till? "+name) {
				n++
			}
		}
		if n != want {
			t.Errorf("the giver has the question of %s %d times, want %d", name, n, want)
		}
	}
}

// loneFleet has these questions that no session is left for.
type loneFleet struct {
	ask      []ledger.Question
	open     map[int64]bool
	answered []string
	fail     error
}

func (f *loneFleet) QuestionsForPeople(context.Context, time.Time) ([]ledger.Question, map[int64]bool, error) {
	return f.ask, f.open, nil
}

func (f *loneFleet) AnswerFor(_ context.Context, id int64, by, text string, _ time.Time) error {
	if f.fail != nil {
		return f.fail
	}
	f.answered = append(f.answered, fmt.Sprintf("%d %s: %s", id, by, text))
	return nil
}

func TestAQuestionWithNobodyLeftIsOneQuietRequestToTheOperators(t *testing.T) {
	m := newRequestRig(t)
	m.ok(opIP, "POST", fleetapi.PathNotifyDevices, `{"token":"ExponentPushToken[op-12345678]","platform":"ios","version":"1.0"}`, nil)
	long := strings.Repeat("which till? ", 600)
	f := &loneFleet{ask: []ledger.Question{{ID: 7, Agent: "agent-03", Task: "T7", Assigner: "cc-1", Text: "which till?"}, {ID: 8, Agent: "agent-05", Task: "T8", Text: long}}, open: map[int64]bool{7: true, 8: true}}
	m.q.Questions = f
	m.byDay(9, 0) // a clock of its own: at night a push waits, and the test would see none
	m.notes.svc.Now = func() time.Time { return m.at }
	loud := m.ask(`{"to":"operator","kind":"question","title":"Blue?"}`)
	m.q.Questions = nil // the first look at the agents' questions comes after the push of that one
	m.step()
	m.notes.svc.Step(context.Background(), m.at)
	m.pushes.take()
	m.q.Questions = f
	reminded := 0
	for range 2 * 24 {
		m.step()
		m.notes.svc.Step(context.Background(), m.at)
		for _, p := range m.pushes.take() {
			if s := fmt.Sprintf("%+v", p); strings.Contains(s, "which till?") || strings.Contains(s, "requests still wait") {
				t.Fatalf("pushed at %s: %s", m.at, s)
			}
			reminded++
		}
		m.at = m.at.Add(time.Hour)
	}
	if reminded == 0 {
		t.Fatal("the request beside them is not brought to mind")
	}
	for _, x := range m.chat.sent {
		if strings.Contains(x.Text, "which till?") || strings.Contains(x.Text, "requests still wait") {
			t.Fatalf("in a chat: %q", x.Text)
		}
	}
	if _, err := m.db.CloseRequest(loud.Request, ledger.RequestWithdrawn, ledger.RequestAnswer{}, false, m.at); err != nil {
		t.Fatal(err)
	}
	l, err := m.db.OpenRequestsKeyed(questionKeys)
	if err != nil || len(l) != 2 {
		t.Fatalf("%d requests, %v", len(l), err)
	}
	m.at = m.at.Add(3 * time.Hour)
	m.step()
	m.notes.svc.Step(context.Background(), m.at)
	if p := m.pushes.take(); len(p) != 0 {
		t.Fatalf("pushed: %+v", p)
	}
	for _, r := range l {
		for _, p := range r.People {
			if p.Chat != "" || p.Role != operatorRole {
				t.Fatalf("asked in a chat, or another than an operator: %+v", p)
			}
		}
	}
	if a, b := m.kinds(adaIP), m.kinds(bobIP); a+b != "" {
		t.Fatalf("others were told: %q %q", a, b)
	}

	// The operator answers the one: it is the agent's, once it gets through. The other is answered elsewhere.
	f.fail = errors.New("the ledger is away")
	if _, err := m.q.answer(l[0].ID, "op@example.com", "app", "", "The left one.", ""); err != nil {
		t.Fatal(err)
	}
	m.step()
	f.fail, f.ask, f.open = nil, nil, map[int64]bool{7: true}
	m.at = m.at.Add(2 * tellAgainAfter)
	m.step()
	m.step()
	if len(f.answered) != 1 || f.answered[0] != "7 op@example.com: The left one." {
		t.Fatalf("answered: %q", f.answered)
	}
	if r, err := m.db.Request(l[1].ID); err != nil || r.State != ledger.RequestWithdrawn {
		t.Fatalf("%+v %v", r, err)
	}
}

func TestARequestOfTheFleetGoesToTheAdminsWhereThereIsNoOrchestrator(t *testing.T) {
	m := newRequestRig(t)
	m.cfg.Orchestrator = config.Orchestrator{None: true, Native: true}
	r := m.ask(`{"from":"cc-1","kind":"fleet","title":"One more build host, please","body":"Two jobs wait an hour."}`)
	if r.Request == 0 || r.Kind != fleetapi.RequestBlocked || !strings.Contains(r.Note, "no orchestrator") {
		t.Fatalf("%+v", r)
	}
	if o := m.kinds(opIP); !strings.Contains(o, "One more build host, please") {
		t.Fatalf("the operators have %q", o)
	}
	if rec := m.api("POST", fleetapi.PathRequests, "lead-token-shop", `{"kind":"fleet","to":"owner","title":"x"}`); rec.Code != 400 {
		t.Fatalf("it named somebody: %d %s", rec.Code, rec.Body)
	}
}

func TestALeadAnswersTheQuestionItWasHandedAndSteersNoFurther(t *testing.T) {
	m := newRequestRig(t)
	m.cfg.Orchestrator = config.Orchestrator{None: true, Native: true}
	ctx, now := context.Background(), time.Now()
	for _, x := range []struct{ task, agent, project string }{{"T-shop", "agent-03", "shop"}, {"T-other", "agent-05", "till"}} {
		if err := m.db.CloseTask("T-op", now, "done", "", ""); err != nil {
			t.Fatal(err)
		}
		if err := errors.Join(m.fleet.Assign(ctx, x.agent, x.task, "operator", "Do it.", now), m.db.SetTaskPlan(x.task, x.project, "", "")); err != nil {
			t.Fatal(err)
		}
		if err := m.fleet.TellKind(ctx, x.agent, "operator", "which till?", ledger.KindQuestion, now); err != nil {
			t.Fatal(err)
		}
	}
	send := func(task, what string) int {
		rec := m.api("POST", "/v1/tasks/"+task+"/"+what, "lead-token-shop", `{"text":"The left one."}`)
		t.Logf("%s %s: %d %s", what, task, rec.Code, rec.Body)
		return rec.Code
	}
	if c := send("T-shop", "answer"); c != 403 {
		t.Fatalf("before it was handed the question: %d", c)
	}
	ticks, err := daemon.New(m.cfg, m.db, func(string) daemon.Box {
		return blindBox{steerBox{&orchBox{}, &boxFake{files: map[string]string{}, grew: make(chan struct{})}}}
	}, nil, m.notifyRig.told)
	if err != nil {
		t.Fatal(err)
	}
	ticks.SetLeadDesk(idleDesk{})
	m.fleet.SetLeadDesk(idleDesk{})
	ticks.Tick(ctx, now.Add(time.Hour))
	if c := send("T-shop", "followup"); c != 403 {
		t.Fatalf("a follow-up: %d", c)
	}
	if c := send("T-other", "answer"); c == 200 {
		t.Fatal("it answered another project's")
	}
	if c := send("T-shop", "answer"); c != 200 {
		t.Fatalf("its answer: %d", c)
	}
	if c := send("T-shop", "answer"); c != 403 {
		t.Fatalf("once it is answered: %d", c)
	}
}

// idleDesk is a desk whose sessions take every word.
type idleDesk struct{}

func (idleDesk) Create(context.Context, fleetapi.DeskCreate) (fleetapi.DeskSession, error) {
	return fleetapi.DeskSession{}, errors.New("none is started here")
}
func (idleDesk) List(context.Context, int) (fleetapi.DeskList, error) {
	return fleetapi.DeskList{}, nil
}
func (idleDesk) Tell(context.Context, string, string, string) error { return nil }
