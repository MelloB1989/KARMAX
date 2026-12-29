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
)

// A day of a live fleet: 33 agents ask, and six people may write to every one of them.
func TestADayOfQuestionsReachesSessionsAndNoPerson(t *testing.T) {
	const agents, people = 33, 6
	var logins, names []string
	for i := range people {
		logins = append(logins, fmt.Sprintf("p%d@example.com", i))
	}
	yaml := gatewayYAML
	for i := range agents {
		name := fmt.Sprintf("agent-%d", 100+i)
		names = append(names, name)
		yaml = strings.Replace(yaml, "agents:\n", fmt.Sprintf("agents:\n  %s: {host: kali, token_env: T%d}\n", name, 100+i), 1)
	}
	m := newNotifyRig(t)
	m.write("groups:\n  steerers:\n    logins: [" + strings.Join(logins, ", ") + "]\n    allow:\n      - {api: agents.watch, agents: [\"agent-*\"]}\n      - {api: agents.steer, agents: [\"agent-*\"]}\n")
	cfg, err := config.Parse([]byte(yaml))
	if err != nil {
		t.Fatal(err)
	}
	box := steerBox{&orchBox{}, &boxFake{files: map[string]string{}, grew: make(chan struct{})}}
	fleet, err := daemon.New(cfg, m.db, func(string) daemon.Box { return box }, nil, m.told)
	if err != nil {
		t.Fatal(err)
	}
	ctx, now := context.Background(), time.Now()
	for i, name := range names {
		if err := fleet.Assign(ctx, name, "T-"+name, "cc-1", "Do it.", now); err != nil {
			t.Fatal(err)
		}
		text := "[question] which till? " + name
		if i == 0 {
			text = "[progress] halfway " + name
		}
		if err := fleet.TellKind(ctx, name, "cc-1", text, ledger.KindQuestion, now); err != nil {
			t.Fatal(err)
		}
	}
	push := m.notes.svc.Push
	m.notes = WithNotify(WithAccess(steerFleet{fleet}, m.notes.groups), &notify.Service{DB: m.db, Push: push}, m.notes.groups)
	for _, l := range logins {
		if _, err := m.notes.svc.Register(notify.Device{Login: l}, fleetapi.NotifyRegister{Token: "ExponentPushToken[" + l[:2] + "-12345678]", Platform: "ios"}); err != nil {
			t.Fatal(err)
		}
	}
	unread := func() (n int) {
		t.Helper()
		for _, l := range logins {
			got, err := m.db.UnreadNotifications(l)
			if err != nil {
				t.Fatal(err)
			}
			n += len(got)
		}
		return n
	}
	look := func() {
		t.Helper()
		x := &Notices{N: m.notes, Of: fleet, Log: t.Logf}
		if err := x.Look(ctx, now); err != nil {
			t.Fatal(err)
		}
	}
	look()
	if n := unread(); n != 0 {
		t.Fatalf("%d notices to people, want 0", n)
	}

	// As it was before: the measured number, and those are what a fleet has open when it starts with this.
	cfg.Notifications.AgentQuestions = "people"
	look()
	if n := unread(); n != agents*people {
		t.Fatalf("%d notices with agent_questions: people, want %d", n, agents*people)
	}
	cfg.Notifications.AgentQuestions = ""
	later := now.Add(time.Hour)
	m.notes.svc.Now = func() time.Time { return later }
	m.notes.svc.Step(ctx, later) // before the first look, even
	look()
	m.notes.svc.Step(ctx, later.Add(time.Hour))
	if n, p := unread(), m.pushes.take(); n != 0 || len(p) != 0 {
		t.Fatalf("%d old notices are open and %d were pushed", n, len(p))
	}

	in, err := fleet.InboxOf("cc-1", 0)
	if err != nil || len(in) != agents {
		t.Fatalf("the session has %d of %d questions: %v", len(in), agents, err)
	}
	for _, name := range names {
		n := 0
		for _, r := range in {
			if strings.HasSuffix(r.Text, name) {
				n++
			}
		}
		if n != 1 {
			t.Errorf("the session has the question of %s %d times", name, n)
		}
	}
}

// adriftFleet has questions that no session can take.
type adriftFleet struct {
	*daemon.Fleet
	l []ledger.Question
}

func (f *adriftFleet) QuestionsAdrift(time.Time) ([]ledger.Question, error) { return f.l, nil }

func TestAnOrchestratorThatIsOffIsOneLineToTheOperatorsWithoutAPush(t *testing.T) {
	m := newNotifyRig(t)
	m.ok(opIP, "POST", fleetapi.PathNotifyDevices, `{"token":"ExponentPushToken[op-12345678]","platform":"ios","version":"1.0"}`, nil)
	f := &adriftFleet{Fleet: m.fleet, l: []ledger.Question{{ID: 7}, {ID: 8}}}
	x := &Notices{N: m.notes, Of: f, Log: t.Logf}
	look := func() {
		t.Helper()
		if err := x.Look(context.Background(), time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	look()
	f.l = f.l[1:] // one was answered meanwhile
	x = &Notices{N: m.notes, Of: f, Log: t.Logf}
	look()
	const line = "question: The orchestrator is off, and questions wait for it"
	if o, a, b := m.kinds(opIP), m.kinds(adaIP), m.kinds(bobIP); o != line || a+b != "" {
		t.Fatalf("the operator %q, Ada %q, Bob %q", o, a, b)
	}
	later := time.Now().Add(time.Hour)
	m.notes.svc.Now = func() time.Time { return later }
	m.notes.svc.Step(context.Background(), later)
	if p := m.pushes.take(); len(p) != 0 {
		t.Fatalf("pushed: %+v", p)
	}
	f.l = nil
	look()
	if o := m.kinds(opIP); o != line+" (read)" {
		t.Fatalf("it is back: %q", o)
	}
}

func TestARequestOfTheFleetGoesToTheOrchestratorAlone(t *testing.T) {
	m := newRequestRig(t)
	r := m.ask(`{"from":"cc-1","kind":"fleet","title":"One more build host, please","body":"Two jobs wait an hour."}`)
	if r.Request != 0 || len(r.People) != 1 || r.People[0].Name != "karmax" {
		t.Fatalf("%+v", r)
	}
	if o := m.kinds(opIP); o != "" {
		t.Fatalf("the operators were told: %q", o)
	}
	for _, in := range []fleetapi.RequestAdd{{To: "owner", Title: "x"}, {Title: "x", Key: "k"}, {Title: "x", Choices: []fleetapi.RequestChoice{{ID: "a"}}}, {}} {
		in.Kind = fleetapi.RequestFleet
		var bad badRequest
		if _, err := askOfFleet(context.Background(), m.fleet, in, "cc-1"); !errors.As(err, &bad) {
			t.Errorf("%+v: %v", in, err)
		}
	}
}
