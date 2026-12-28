package server

import (
	"context"
	"testing"

	"github.com/MelloB1989/karmax/fleet/internal/allow"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
)

// Whoever reads or writes in the session of a project's lead sees the briefs it
// gives and the reports it gets, and with desk.send words them too. That
// session itself gets no memory then, so its workers must get none either.
func TestReviewALeadsWorkerHasNoMoreThanTheLeadsSession(t *testing.T) {
	task := ledger.Task{ID: "T", Agent: "agent-07", Assigner: "lead-shop"}
	for name, rule := range map[string]string{
		"reads its session, by project": `{api: desk.view, projects: [shop]}`,
		"writes to it, by project":      `{api: desk.send, projects: [shop]}`,
		"reads its session, by name":    `{api: desk.view, sessions: [lead-shop]}`,
	} {
		p := newPeopleRig(t, peopleGroups+"  w:\n    logins: [carol@example.org]\n    allow: ["+rule+"]\n")
		lead := fleetapi.DeskSession{Name: "lead-shop", Label: "lead shop"}
		theirs := []Grant{{Name: "devs", Group: p.Groups.now()["devs"]}}
		if is := p.Groups.DeskReach(theirs, "ada@example.com", false, nil, lead); !is.None {
			t.Fatalf("%s: the session of the lead itself has memory: %+v", name, is)
		}
		if who, err := p.worker(task); err == nil {
			t.Errorf("%s: the lead's worker has the shared memory (%+v), with notes %q", name, who, p.BriefNotes(context.Background(), task, "What is known of the payroll?"))
		}
	}
}

// Who may steer an agent on another project's work runs commands in the same
// container, where the work of its other slot can be read. The same person
// with trusted tasks there counts.
func TestReviewWhoSteersAnotherSlotCounts(t *testing.T) {
	ada := ledger.Task{ID: "T", Agent: "agent-07:2", Assigner: "ada@example.com/laptop", Given: "nADA"}
	p := newPeopleRig(t, peopleGroups+`  w:
    logins: [carol@example.org]
    allow:
      - {api: agents.watch, agents: [agent-07], projects: [bank]}
      - {api: agents.steer, agents: [agent-07], projects: [bank]}
`)
	if len(p.Groups.now()["w"].Allow) != 2 {
		t.Fatal("the group does not count")
	}
	if _, err := p.worker(ada); err == nil {
		t.Error("carol can steer agent-07 on the work of another project and has no right to memory, yet agent-07:2 has it")
	}
}

// A right to memory that was taken away in a file with a mistake elsewhere.
func TestReviewNoMemoryWhileTheFileOfRightsIsBad(t *testing.T) {
	p := newPeopleRig(t, peopleGroups)
	if rec := p.m.do(adaIP, "GET", "/v1/memory/recall?q=invoices", ""); rec.Code != 200 {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	p.m.write(`groups:
  devs:
    logins: [ada@example.com]
    allow: [{api: quota.view}
`)
	p.Groups.now()
	if p.Groups.why == "" || !p.Groups.bad {
		t.Fatal("the file is not bad")
	}
	if rec := p.m.do(adaIP, "GET", "/v1/memory/recall?q=invoices", ""); rec.Code == 200 {
		t.Errorf("ada reads the shared memory while the file is bad: %s", rec.Body)
	}
	if who, err := p.worker(ledger.Task{ID: "T", Agent: "agent-07", Assigner: "ada@example.com/laptop", Given: "nADA"}); err == nil {
		t.Errorf("so does their agent, as %+v", who)
	}
}

// The client chooses the words and how many, nothing else.
func TestReviewTheClientCannotChooseForWhom(t *testing.T) {
	p := newPeopleRig(t, peopleGroups)
	rec := p.m.do(adaIP, "GET", "/v1/memory/recall?q=x&limit=9999&reach=all&login=bob@example.org&asker=bob@example.org&without_own=false&boundary=other", `{"asker":{"login":"bob@example.org","reach":"all"}}`)
	if rec.Code != 200 || len(p.asked) != 1 {
		t.Fatalf("%d %s, asked %v", rec.Code, rec.Body, p.asked)
	}
	if a := p.asked[0]; a.Login != "ada@example.com" || a.Reach != allow.ReachShared || !a.WithoutOwn || a.Boundary != "acme" {
		t.Errorf("asked as %+v", a)
	}
}
