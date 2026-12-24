package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/store"
)

func approvalNow(t *testing.T, s *Server, id string, done func(store.StoredProposal) bool) store.StoredProposal {
	t.Helper()
	for end := time.Now().Add(5 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		p, err := s.store.GetProposal(id)
		if err != nil {
			t.Fatal(err)
		}
		if done(*p) {
			return *p
		}
		if time.Now().After(end) {
			t.Fatalf("%s is %q and %q", id, p.Status, p.RunState)
		}
	}
}

func raised(t *testing.T, s *Server, id, action string) store.StoredProposal {
	t.Helper()
	if err := s.store.CreateProposal(store.StoredProposal{ID: id, AgentID: "nexus", Title: "Pay " + id, ProposedAction: action}); err != nil {
		t.Fatal(err)
	}
	p, err := s.store.GetProposal(id)
	if err != nil {
		t.Fatal(err)
	}
	return *p
}

// What a session holds decides nothing, an edit least of all.
func TestASessionsTokenDecidesNoApproval(t *testing.T) {
	for _, ship := range []string{"", "1"} {
		t.Setenv("KARMAX_SELFSHIP", ship)
		s := newScopeTestServer(t, "full", "browser")
		s.workerToken = "worker"
		r := watchRuns(s)
		raised(t, s, "p", "pay 5")
		for _, body := range []string{`{"decision":"approve"}`, `{"decision":"approve","edit":"pay 5000"}`, `{"decision":"reject","note":"x"}`} {
			for _, token := range []string{"browser", "worker"} {
				req := httptest.NewRequest(http.MethodPost, "/api/proposals/p/decision", strings.NewReader(body))
				req.Header.Set("Authorization", "Bearer "+token)
				w := httptest.NewRecorder()
				s.Handler().ServeHTTP(w, req)
				if p, _ := s.store.GetProposal("p"); w.Code != http.StatusForbidden || p.Status != "pending" || len(r.prompts) != 0 {
					t.Errorf("ship %q, %s, %s: %d, %s", ship, token, body, w.Code, p.Status)
				}
			}
		}
	}
}

func TestAChatsYesRunsWhatWasShownAndNoMore(t *testing.T) {
	s := newTaskTestServer(t)
	r := watchRuns(s)
	p := raised(t, s, "p", "pay 5")
	if err := s.DecideShown(p, "approve", "make it 5000", "operator (whatsapp)"); err != nil {
		t.Fatal(err)
	}
	r.wait(t)
	if strings.Contains(r.prompts[0], "5000") || !strings.HasSuffix(r.prompts[0], "Action: pay 5") {
		t.Errorf("%q", r.prompts[0])
	}
	if p := approvalNow(t, s, "p", func(p store.StoredProposal) bool { return p.RunState == store.RunDone }); p.Status != "executed" || p.DecisionNote != "make it 5000" {
		t.Errorf("%+v", p)
	}

	// Another text than the one that was agreed to.
	was := raised(t, s, "q", "pay 5")
	if _, err := s.store.DB().Exec("UPDATE proposals SET proposed_action = 'pay 5000' WHERE id = 'q'"); err != nil {
		t.Fatal(err)
	}
	if err := s.DecideShown(was, "approve", "", "operator (whatsapp)"); err == nil {
		t.Error("a yes to pay 5 approved 5000")
	}
}

// A stop between the yes and the doing loses neither, and does nothing twice.
func TestApprovalsGoOnAfterAStop(t *testing.T) {
	s := newTaskTestServer(t)
	r := watchRuns(s)
	var told, again []string
	s.OnApprovals(func(p store.StoredProposal) {
		r.mu.Lock()
		defer r.mu.Unlock()
		again = append(again, p.ID)
	}, func(p store.StoredProposal, text string) {
		r.mu.Lock()
		defer r.mu.Unlock()
		told = append(told, p.ID+": "+text)
	})
	for _, id := range []string{"agreed", "edited", "begun", "changed"} {
		edit := ""
		if id == "edited" {
			edit = "pay 6"
		}
		if won, err := s.store.AgreeProposal(raised(t, s, id, "pay 5"), edit, "", ""); err != nil || !won {
			t.Fatal(won, err)
		}
	}
	if won, err := s.store.MoveRun("begun", store.RunAgreed, store.RunRunning, ""); err != nil || !won {
		t.Fatal(won, err)
	}
	if _, err := s.store.DB().Exec("UPDATE proposals SET proposed_action = 'pay 5000' WHERE id = 'changed'"); err != nil {
		t.Fatal(err)
	}
	for range 2 { // two starts, the second with nothing left to do
		if err := s.ResumeApprovals(); err != nil {
			t.Fatal(err)
		}
		for id, state := range map[string]string{"agreed": store.RunDone, "edited": store.RunDone, "begun": store.RunUnknown, "changed": ""} {
			approvalNow(t, s, id, func(p store.StoredProposal) bool { return p.RunState == state })
		}
	}
	time.Sleep(50 * time.Millisecond)
	r.mu.Lock()
	defer r.mu.Unlock()
	if all := strings.Join(r.prompts, "|"); len(r.prompts) != 2 || !strings.Contains(all, "Action: pay 5|") && !strings.HasSuffix(all, "Action: pay 5") || !strings.Contains(all, "pay 6") {
		t.Errorf("ran %q", r.prompts)
	}
	if len(told) != 1 || !strings.HasPrefix(told[0], "begun: ") || len(again) != 1 || again[0] != "changed" {
		t.Errorf("told %q, asked again for %q", told, again)
	}
	if p, _ := s.store.GetProposal("changed"); p.Status != "pending" {
		t.Error(p.Status)
	}
}

func TestAFailedRunSaysSo(t *testing.T) {
	s := newTaskTestServer(t)
	s.runApproved = func(context.Context, string) (string, error) { return "", context.Canceled }
	if err := s.DecideShown(raised(t, s, "p", "pay 5"), "approve", "", "x"); err != nil {
		t.Fatal(err)
	}
	approvalNow(t, s, "p", func(p store.StoredProposal) bool { return p.Status == "failed" && p.RunState == store.RunFailed })
}
