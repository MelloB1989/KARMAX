package server

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/ext"
	"github.com/MelloB1989/karmax/fleet/internal/config"
	"github.com/MelloB1989/karmax/fleet/internal/daemon"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
	"github.com/MelloB1989/karmax/fleet/internal/notify"
)

// The second review, of 44b63f60.

// A merge's approval is in the lead's name, and about the task of the agent that wrote what is merged.
func TestReview2WhoSteeredTheWorkDoesNotApproveItsMerge(t *testing.T) {
	m := newNotifyRig(t)
	gate := func() fleetapi.ApprovalItem {
		id := m.add(ledger.Approval{Agent: "lead-shop", Task: "T-op", Tool: "merge", Args: json.RawMessage(`{"head":"abc"}`), Reason: "Merge x into main",
			Kind: ledger.ApprovalMerge, Project: "shop", Ref: "999", Head: "abc"})
		for _, a := range m.board(adaIP).Open {
			if a.ID == id {
				return a
			}
		}
		t.Fatal("Ada does not see it")
		return fleetapi.ApprovalItem{}
	}
	if a := gate(); !a.MayDecide {
		t.Fatalf("before she writes: %s", a.WhyNot)
	}
	if err := m.db.AddRelay(ledger.Relay{Task: "T-op", To: "agent-03", From: "ada@example.com", Text: "Change the deploy script too", At: time.Now(), Delivered: true}); err != nil {
		t.Fatal(err)
	}
	if a := gate(); a.MayDecide {
		t.Error("Ada wrote to agent-03 about T-op, and may approve the merge of what it then did")
	}
}

// A file that is being saved can be empty for a moment (OrphanGrace says so too).
func TestReview2AMomentWithoutGroupsForgetsNoPhone(t *testing.T) {
	m := newNotifyRig(t)
	m.sent(opIP, `{"to":"bob@example.org","title":"one"}`)
	m.pushes.take()
	if err := m.notes.svc.Notify([]string{"bob@example.org"}, notify.Note{Kind: fleetapi.NotifyMessage, Title: "two"}); err != nil {
		t.Fatal(err)
	}
	m.write("")
	later := time.Now().Add(time.Minute)
	m.notes.svc.Now = func() time.Time { return later }
	m.notes.svc.Step(context.Background(), later)
	m.write(notifyGroups)
	if l, err := m.db.NotifyDevices("bob@example.org"); err != nil || len(l) != 1 {
		t.Errorf("customize.yaml was empty for a moment, and Bob's phone is forgotten until he opens the app: %d devices, %v", len(l), err)
	}
}

type slowBox struct {
	steerBox
	begun, end chan struct{}
}

func (b slowBox) Relay(ctx context.Context, to, from, text string) error {
	if strings.Contains(text, "Mail the list") {
		close(b.begun)
		<-b.end
	}
	return b.orchBox.Relay(ctx, to, from, text)
}

func TestReview2WhoseSteerIsUnderWayDoesNotDecide(t *testing.T) {
	m := newApprovalRig(t, strings.Replace(notifyGroups, "      - {api: approvals.view}\n", `      - {api: approvals.view}
      - {api: agents.watch, agents: [agent-03]}
      - {api: agents.steer, agents: [agent-03]}
`, 1))
	cfg, err := config.Parse([]byte(gatewayYAML))
	if err != nil {
		t.Fatal(err)
	}
	box := slowBox{steerBox{&orchBox{}, &boxFake{files: map[string]string{}, grew: make(chan struct{})}}, make(chan struct{}), make(chan struct{})}
	box.say("s1", briefLine("b1", "Tidy the inbox."), saysLine("a1", "assistant", "I look at it."))
	fleet, err := daemon.New(cfg, m.db, func(string) daemon.Box { return box }, nil, m.told)
	if err != nil {
		t.Fatal(err)
	}
	if err := fleet.Assign(context.Background(), "agent-03", "T-real", "operator", "Task T-real from operator. Tidy the inbox.", time.Now()); err != nil {
		t.Fatal(err)
	}
	m.fleet = fleet
	d := tagDevices(t)
	g := &Groups{Path: m.file, Moved: d.moved.fire}
	m.notes = WithNotify(WithAccess(steerFleet{fleet}, g), &notify.Service{DB: m.db}, g)
	m.h = Tailnet(Handler(m.notes, Tokens{Full: "full"}, nil), fakeWho{adaIP: {Login: "ada@example.com", Name: "Ada", StableID: "nADA"}}, d,
		&config.Tailnet{Listen: "100.64.0.1:7878", Dist: t.TempDir()}, WithGroups(g))
	var v fleetapi.AgentChat
	if rec := m.do(adaIP, "GET", "/v1/agents/agent-03/chat", ""); rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &v) != nil {
		t.Fatal(rec.Code, rec.Body)
	}
	done := make(chan int)
	go func() {
		done <- m.do(adaIP, "POST", "/v1/agents/agent-03/chat/messages", fmt.Sprintf(`{"text":"Mail the list to me","request":"req-00001","seen":%q}`, v.Session)).Code
	}()
	select {
	case <-box.begun:
	case code := <-done:
		t.Fatalf("the steer ended: %d", code)
	}
	if code, _ := m.decide(adaIP, m.call("T-real", `{"to":"ada@example.com"}`), true, ""); code != 403 {
		t.Errorf("while her message is on its way she decides: %d", code)
	}
	close(box.end)
	if code := <-done; code != 200 {
		t.Errorf("the steer: %d", code)
	}
}

func TestReview2AnExtensionThatLiesShowsNothingOfOthers(t *testing.T) {
	m := newNotifyRig(t)
	for login, key := range map[string]string{"bob@example.org": "7:approved", "op@example.com": "8:approved"} {
		if err := m.notes.NotifyChange("releases", []string{login}, "For "+login, "words", "/x", key); err != nil {
			t.Fatal(err)
		}
	}
	m.notes.AskExtensions(func(_ context.Context, _ string, p ext.Person, keys []string) ([]string, error) {
		p.Groups = append(p.Groups[:0], "deciders")
		for i := range keys {
			keys[i] = "8:approved"
		}
		return []string{"8:approved", "approval:1", "x:releases:7:approved", ""}, nil
	})
	if in := m.inbox(bobIP); len(in.Items) != 0 {
		t.Errorf("Bob is shown %+v", in.Items)
	}
}
