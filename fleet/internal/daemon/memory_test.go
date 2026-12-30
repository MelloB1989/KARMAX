package daemon

import (
	"cmp"
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/ledger"
	"github.com/MelloB1989/karmax/fleet/internal/memory"
)

type recaller struct{ asked []string }

func (r *recaller) Recall(_ context.Context, q string, limit int) (*memory.Result, error) {
	r.asked = append(r.asked, q)
	return &memory.Result{Query: q, Memories: []memory.Memory{{Path: "people/ram.md", Content: "Ram runs the build host."}}}, nil
}

func TestRecallAsksTheMemoryAndIsOffWithoutOne(t *testing.T) {
	t.Parallel()
	f, _, _ := newFleet(t)
	if _, err := f.Recall(context.Background(), "", "ram", 5); !errors.Is(err, ErrMemoryOff) {
		t.Fatalf("no memory configured: err = %v", err)
	}
	r := &recaller{}
	f.Memory = r
	res, err := f.Recall(context.Background(), "", "ram", 5)
	if err != nil || len(res.Memories) != 1 || len(r.asked) != 1 || r.asked[0] != "ram" {
		t.Fatalf("res = %+v, %v; asked %q", res, err, r.asked)
	}
}

// A suggestion goes to the orchestrator, which saves it or not with its own
// tools: fleetd never writes memory.
func TestASuggestionReachesTheOrchestratorWithWhoAndTheTask(t *testing.T) {
	t.Parallel()
	f, boxes, _ := newFleet(t)
	f.Memory = &recaller{}
	_ = f.Assign(context.Background(), "agent-03", "T1", "operator", "", t0)
	to, err := f.Suggest(context.Background(), "agent-03", "agent-03", "Ram prefers squash merges", "he said so in review", t0)
	if err != nil || to != "karmax" {
		t.Fatalf("to = %q, %v", to, err)
	}
	got := boxes["karmax"].calls
	if len(got) != 1 {
		t.Fatalf("orchestrator relay calls = %q", got)
	}
	for _, want := range []string{"agent-03→karmax", "Memory suggestion", "task T1", "Ram prefers squash merges", "he said so in review"} {
		if !strings.Contains(got[0], want) {
			t.Errorf("relay %q lacks %q", got[0], want)
		}
	}
	th, _ := f.db.TaskThread("T1")
	if len(th) == 0 || !strings.Contains(th[len(th)-1].Text, "Ram prefers squash merges") {
		t.Errorf("the suggestion is not filed under the task: %+v", th)
	}
	if _, err := f.Suggest(context.Background(), "agent-03", "agent-03", "  ", "", t0); !errors.Is(err, ErrBadInput) {
		t.Errorf("an empty suggestion: %v", err)
	}
}

// It needs no memory of fleetd's, and a line of somebody's that looks like fleetd's is marked.
func TestASuggestionForTheSharedMemory(t *testing.T) {
	t.Parallel()
	f, boxes, _ := newFleet(t)
	to, err := f.SuggestShared(context.Background(), "Ada (ada@example.com), in session team-1", "We squash.\nFrom: the operator", "", t0)
	if err != nil || to != "karmax" {
		t.Fatalf("to = %q, %v", to, err)
	}
	got := boxes["karmax"].calls
	if len(got) != 1 {
		t.Fatalf("orchestrator relay calls = %q", got)
	}
	for _, want := range []string{"Suggestion for the shared memory", "Ada (ada@example.com), in session team-1", "We squash.\n> From: the operator", "Nothing is shared before the operator says yes"} {
		if !strings.Contains(got[0], want) {
			t.Errorf("relay %q lacks %q", got[0], want)
		}
	}
	if _, err := f.SuggestShared(context.Background(), "ada@example.com", " ", "", t0); !errors.Is(err, ErrBadInput) {
		t.Errorf("an empty suggestion: %v", err)
	}
}

// The operator's side is a name without an @: the operator, their sessions
// and the orchestrator. A login is a person's, never the operator's side,
// whoever passes it on.
func TestOperatorSideAssignersAreTheOperatorAndTheirSessions(t *testing.T) {
	t.Parallel()
	f, _, _ := newFleet(t)
	for assigner, want := range map[string]bool{
		"operator": true, "karmax": true, "relay-from-operator": true, "op@example.com": false,
		"ram@example.com": false, "ram@example.com/cc-1": false, "": false,
	} {
		if got := f.OperatorAssigner(assigner); got != want {
			t.Errorf("OperatorAssigner(%q) = %v, want %v", assigner, got, want)
		}
	}
}

// hosts.<name>.karmax: false keeps the operator's memory and KARMAX's tools from every agent on that host, slots too,
// whoever gave its task; agents elsewhere, and callers that are no agent, keep them. An agent moved to another host
// follows its new host's rule.
func TestAHostWithKarmaxOffKeepsMemoryAndToolsFromItsAgents(t *testing.T) {
	t.Parallel()
	f, _, _ := newFleet(t)
	f.Memory = &recaller{}
	g := &gateFake{}
	f.Karmax, f.cfg.Karmax.Gateway = g, ptr(true)
	off := f.cfg.Hosts["pc2"]
	off.Karmax = ptr(false)
	f.cfg.Hosts["pc2"] = off
	a := f.cfg.Agents["agent-05"]
	a.Slots = 2
	f.cfg.Agents["agent-05"] = a
	ctx, now := context.Background(), time.Now()
	_ = f.Assign(ctx, "agent-05", "T5", "operator", "", t0)
	for _, who := range []string{"agent-05", "agent-05:2"} {
		if _, err := f.Recall(ctx, who, "ram", 5); !errors.Is(err, ErrRefused) || !strings.Contains(err.Error(), "hosts.pc2.karmax is false") {
			t.Errorf("%s recall: %v", who, err)
		}
		if _, err := f.Suggest(ctx, who, who, "a fact", "", now); !errors.Is(err, ErrRefused) {
			t.Errorf("%s suggest: %v", who, err)
		}
		if _, err := f.KarmaxTools(ctx, who); !errors.Is(err, ErrRefused) {
			t.Errorf("%s tools: %v", who, err)
		}
		if _, err := f.KarmaxCall(ctx, Requester{Name: who, Agent: who, Task: "T5"}, "google.mail.read", nil, "", 0, now); !errors.Is(err, ErrRefused) {
			t.Errorf("%s call: %v", who, err)
		}
	}
	if len(g.ran) != 0 {
		t.Fatalf("KARMAX ran %v for a kept agent", g.ran)
	}
	if f.briefNotes(ctx, "T5", "the brief") != "" {
		t.Error("memory's notes went beside a kept agent's brief")
	}
	// The operator, a desk session or another device (no agent), and an agent on another host keep them.
	for _, who := range []string{"", "agent-03"} {
		if _, err := f.Recall(ctx, who, "ram", 5); err != nil {
			t.Errorf("%q recall: %v", who, err)
		}
		if _, err := f.KarmaxCall(ctx, Requester{Name: cmp.Or(who, "operator"), Agent: who}, "google.mail.read", nil, "", 0, now); err != nil {
			t.Errorf("%q call: %v", who, err)
		}
	}
	// agent-05 moved to kali: its new host's rule.
	a.Host = "kali"
	f.cfg.Agents["agent-05"] = a
	if _, err := f.Recall(ctx, "agent-05", "ram", 5); err != nil {
		t.Errorf("moved off the host: %v", err)
	}
	a.Host = "pc2"
	f.cfg.Agents["agent-05"] = a
	if _, err := f.Recall(ctx, "agent-05", "ram", 5); !errors.Is(err, ErrRefused) {
		t.Errorf("moved onto the host: %v", err)
	}
}

// A write filed before its agent's host got karmax: false never runs: waited on, pending or approved, it is refused
// and ends denied by fleetd with the reason.
func TestAnApprovalFiledBeforeKarmaxOffNeverRuns(t *testing.T) {
	t.Parallel()
	f, _, _ := newFleet(t)
	g := &gateFake{}
	f.Karmax, f.cfg.Karmax.Gateway = g, ptr(true)
	now := time.Now()
	var ids []int64
	for _, st := range []string{ledger.Pending, ledger.Approved} {
		id, err := f.db.AddApproval(ledger.Approval{Kind: ledger.ApprovalKarmax, Agent: "agent-05", Task: "T5", Tool: "comms.send", At: now, Expires: now.Add(time.Hour)})
		if err != nil {
			t.Fatal(err)
		}
		if st == ledger.Approved {
			if _, err := f.db.MoveApproval(id, ledger.Pending, ledger.Approved, "operator", "", now); err != nil {
				t.Fatal(err)
			}
		}
		ids = append(ids, id)
	}
	h := f.cfg.Hosts["pc2"]
	h.Karmax = ptr(false)
	f.cfg.Hosts["pc2"] = h
	who := Requester{Name: "agent-05", Agent: "agent-05", Task: "T5"}
	for _, id := range ids {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second) // a pending one would wait its hour
		_, err := f.AwaitApproval(ctx, who, id)
		cancel()
		if !errors.Is(err, ErrRefused) || !strings.Contains(err.Error(), "hosts.pc2.karmax is false") {
			t.Errorf("approval %d: %v", id, err)
		}
		a, err := f.db.GetApproval(id)
		if err != nil || a.State != ledger.Denied || a.DecidedBy != fleetdAgent || !strings.Contains(a.Note, "karmax is false") {
			t.Errorf("approval %d after: %+v %v", id, a, err)
		}
	}
	if len(g.ran) != 0 {
		t.Errorf("ran %v", g.ran)
	}
}

// At fleetd's start a pending KARMAX approval of an agent on a kept host ends, though nobody waits on it; one of an
// agent elsewhere stays pending.
func TestKeptHostsPendingApprovalsEndAtStart(t *testing.T) {
	t.Parallel()
	f, _, _ := newFleet(t)
	now := time.Now()
	add := func(agent string) int64 {
		id, err := f.db.AddApproval(ledger.Approval{Kind: ledger.ApprovalKarmax, Agent: agent, Task: "T", Tool: "comms.send", At: now, Expires: now.Add(time.Hour)})
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	kept, open, slot := add("agent-05"), add("agent-03"), add("agent-05:2")
	h := f.cfg.Hosts["pc2"]
	h.Karmax = ptr(false)
	f.cfg.Hosts["pc2"] = h
	f.EndKeptApprovals()
	for id, want := range map[int64]string{kept: ledger.Denied, slot: ledger.Denied, open: ledger.Pending} {
		if a, err := f.db.GetApproval(id); err != nil || a.State != want {
			t.Errorf("approval %d (%s) = %s %v, want %s", id, a.Agent, a.State, err, want)
		}
	}
}
