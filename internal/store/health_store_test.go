package store

import (
	"testing"
	"time"
)

func TestFailuresAreCountedPerSourceWithinTheWindow(t *testing.T) {
	s := newTestStore(t)
	run := func(id, loop, status, msg string) {
		t.Helper()
		if err := s.StartLoopRun(LoopRun{ID: id, Loop: loop, Attempt: 1, StartedAt: time.Now()}); err != nil {
			t.Fatal(err)
		}
		if err := s.FinishLoopRun(id, loop, status, msg, 1, nil); err != nil {
			t.Fatal(err)
		}
	}
	run("1", "digest", "failed", "first")
	run("2", "digest", "dead", "second")
	run("3", "digest", "ok", "")
	run("4", "watch", "waiting", "parked")

	got, err := s.LoopFailuresSince(time.Now().Add(-time.Hour))
	if err != nil || len(got) != 1 || got[0].Name != "digest" || got[0].Count != 2 || got[0].LastError != "second" {
		t.Fatalf("failures = %+v %v", got, err)
	}
	if got, _ = s.LoopFailuresSince(time.Now().Add(time.Hour)); len(got) != 0 {
		t.Errorf("failures outside the window = %+v", got)
	}

	if err := s.RecordDeadLetter(DeadLetter{Subscriber: "loops", EventID: "e", Kind: "comms.message", Attempts: 3, LastError: "boom"}); err != nil {
		t.Fatal(err)
	}
	if got, err = s.DeadLettersSince(time.Now().Add(-time.Hour)); err != nil || len(got) != 1 || got[0].Name != "loops" || got[0].LastError != "boom" {
		t.Errorf("dead letters = %+v %v", got, err)
	}

	if _, err := s.StartAgentTurn(AgentTurn{ID: "t", AgentID: "main", EventID: "ev", EventKind: "comms.message", EventJSON: "{}", Attempt: 1}); err != nil {
		t.Fatal(err)
	}
	if err := s.FinishAgentTurn("ev", TurnFailed, "no model"); err != nil {
		t.Fatal(err)
	}
	if got, err = s.TurnFailuresSince(time.Now().Add(-time.Hour)); err != nil || len(got) != 1 || got[0].Name != "main" || got[0].LastError != "no model" {
		t.Errorf("turn failures = %+v %v", got, err)
	}
}

func TestProposalsAreListedOldestFirstByStatusAndAge(t *testing.T) {
	s := newTestStore(t)
	for _, p := range []struct {
		id, status string
		age        time.Duration
	}{{"new", "pending", time.Hour}, {"old", "pending", 72 * time.Hour}, {"done", "rejected", 72 * time.Hour}} {
		if err := s.CreateProposal(StoredProposal{ID: p.id, Title: p.id, Status: p.status}); err != nil {
			t.Fatal(err)
		}
		if _, err := s.exec(`UPDATE proposals SET created_at = ? WHERE id = ?`, time.Now().Add(-p.age), p.id); err != nil {
			t.Fatal(err)
		}
	}
	ids := func(status string, before, after time.Time, limit int) (out []string, total int) {
		t.Helper()
		ps, total, err := s.ProposalsByAge(status, before, after, limit)
		if err != nil {
			t.Fatal(err)
		}
		for _, p := range ps {
			out = append(out, p.ID)
		}
		return out, total
	}
	none := time.Time{}
	if got, total := ids("pending", none, none, 1); total != 2 || len(got) != 1 || got[0] != "old" {
		t.Errorf("pending = %v of %d", got, total)
	}
	if got, _ := ids("pending", time.Now().Add(-48*time.Hour), none, 10); len(got) != 1 || got[0] != "old" {
		t.Errorf("older than 48h = %v", got)
	}
	if got, _ := ids("", none, time.Now().Add(-48*time.Hour), 10); len(got) != 1 || got[0] != "new" {
		t.Errorf("newer than 48h = %v", got)
	}
}
