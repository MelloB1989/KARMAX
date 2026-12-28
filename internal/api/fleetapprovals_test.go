package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/agent"
	"github.com/MelloB1989/karmax/internal/config"
	"github.com/MelloB1989/karmax/internal/store"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"
)

const fleetToken = "a-token-of-the-fleet-alone-1234"

// fleetServer is a server open to a fleetd, whose code is "RIGHT".
func fleetServer(t *testing.T) (*Server, *runs) {
	t.Helper()
	s := newScopeTestServer(t, "full", "browser")
	s.workerToken = "worker"
	if err := s.SetFleetToken(fleetToken); err != nil {
		t.Fatal(err)
	}
	s.OnFleetApprovals(func(_ store.StoredProposal, code, _ string) error {
		if code != "RIGHT" {
			return FleetCodeAsked("it takes its code")
		}
		return nil
	}, nil)
	return s, watchRuns(s)
}

func fleetCall(t *testing.T, s *Server, method, path, token string, in any) (int, map[string]any) {
	t.Helper()
	b, _ := json.Marshal(in)
	req := httptest.NewRequest(method, path, strings.NewReader(string(b)))
	req.Header.Set("Authorization", "Bearer "+token)
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, req)
	out := map[string]any{}
	_ = json.Unmarshal(w.Body.Bytes(), &out)
	return w.Code, out
}

type said map[string]any

func fleetDecide(t *testing.T, s *Server, p store.StoredProposal, more said) (int, map[string]any) {
	t.Helper()
	in := said{"approve": true, "seen": p.Hash(), "by": FleetPerson{Login: "asha@example.com", Name: "Asha Example"}}
	for k, v := range more {
		in[k] = v
	}
	return fleetCall(t, s, http.MethodPost, "/api/fleet/approvals/"+p.ID+"/decision", fleetToken, in)
}

func offFloor(t *testing.T, s *Server, id string) store.StoredProposal {
	t.Helper()
	raised(t, s, id, "do "+id)
	if err := s.store.SetProposalFloor(id, store.FloorOff); err != nil {
		t.Fatal(err)
	}
	p, _ := s.store.GetProposal(id)
	return *p
}

func statusOf(t *testing.T, s *Server, id string) store.StoredProposal {
	t.Helper()
	p, err := s.store.GetProposal(id)
	if err != nil || p == nil {
		t.Fatal(err)
	}
	return *p
}

func TestTheFleetTokenOpensTheApprovalsAlone(t *testing.T) {
	s, _ := fleetServer(t)
	raised(t, s, "p", "pay 5")
	const list = "/api/fleet/approvals"
	for _, token := range []string{"full", "browser", "worker", "", "a-token-of-the-fleet-alone-123"} {
		if code, _ := fleetCall(t, s, http.MethodGet, list, token, nil); code != http.StatusUnauthorized && code != http.StatusForbidden {
			t.Errorf("%q reads the fleet's list: %d", token, code)
		}
		if code, _ := fleetCall(t, s, http.MethodPost, list+"/p/decision", token, said{}); code != http.StatusUnauthorized && code != http.StatusForbidden {
			t.Errorf("%q decides: %d", token, code)
		}
	}
	if code, _ := fleetCall(t, s, http.MethodGet, list, fleetToken, nil); code != http.StatusOK {
		t.Errorf("the fleet does not read its list: %d", code)
	}
	for _, route := range []string{"GET /api/proposals", "POST /api/proposals/p/decision", "POST /api/tools/propose", "GET /api/tools", "POST /api/chat",
		"GET /api/notifications", "GET /api/memory/entries", "POST /api/memory/recall-for", "GET /api/chat/conversations"} {
		method, path, _ := strings.Cut(route, " ")
		if code, _ := fleetCall(t, s, method, path, fleetToken, said{"decision": "approve"}); code != http.StatusUnauthorized {
			t.Errorf("the fleet's token gets %d at %s", code, route)
		}
	}
	if p := statusOf(t, s, "p"); p.Status != "pending" {
		t.Errorf("it is %s", p.Status)
	}
}

func TestTheFleetsDoorIsShutUnlessItHasAKeyOfItsOwn(t *testing.T) {
	s := newScopeTestServer(t, "the-full-token-of-this-karmax", "the-browser-token-of-this-karmax")
	s.SetWorkerToken("the-worker-token-of-this-karmax")
	for token, bad := range map[string]bool{"": false, "short": true, "the-full-token-of-this-karmax": true, "the-browser-token-of-this-karmax": true, "the-worker-token-of-this-karmax": true} {
		if err := s.SetFleetToken(token); (err != nil) != bad {
			t.Errorf("%q: %v", token, err)
		}
		if code, _ := fleetCall(t, s, http.MethodGet, "/api/fleet/approvals", token, nil); code < 400 {
			t.Errorf("%q opens it: %d", token, code)
		}
	}
	// With no full token everything else is open: not this.
	open := New("127.0.0.1:0", 0, "", "", s.agents, s.store, nil, nil, &config.KarmaxConfig{}, s.log)
	if code, _ := fleetCall(t, open, http.MethodGet, "/api/fleet/approvals", "", nil); code != http.StatusNotFound {
		t.Errorf("no tokens at all open it: %d", code)
	}
}

func TestTheFleetIsGivenWordsAndNoContext(t *testing.T) {
	s, _ := fleetServer(t)
	for _, p := range []store.StoredProposal{
		{ID: "own", Title: "Pay the printer", Summary: "It is due", Context: "PRIVATE CHAT", ProposedAction: "pay 5", Floor: "payments", RaisedIn: store.RaisedOwn, RaisedBy: "whatsapp|1|PRIVATE KEY|2"},
		{ID: "chat", Title: "Log in", ProposedAction: "export API_KEY=sk-abcdefghijklmnopqrstuvwxyz123456", RaisedIn: store.RaisedChat},
		{ID: "who", Kind: WorkProposal, Title: "x belongs to y", ProposedAction: "move it", Floor: "f"},
		{ID: "how", Kind: HowtoProposal, Title: "Keep it", ProposedAction: "steps", Floor: "f"},
	} {
		if err := s.store.CreateProposal(p); err != nil {
			t.Fatal(err)
		}
	}
	offFloor(t, s, "off")
	done := offFloor(t, s, "done")
	if err := s.store.DecideProposalBy(done.ID, "executed", "PRIVATE NOTE", "operator (whatsapp)"); err != nil {
		t.Fatal(err)
	}
	if err := s.store.SetProposalResult(done.ID, "executed", "PRIVATE ANSWER"); err != nil {
		t.Fatal(err)
	}
	old := offFloor(t, s, "old")
	if err := s.store.DecideProposalBy(old.ID, "rejected", "", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := s.store.DB().Exec("UPDATE proposals SET decided_at = datetime('now','-8 days') WHERE id = 'old'"); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodGet, "/api/fleet/approvals", nil)
	req.Header.Set("Authorization", "Bearer "+fleetToken)
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, req)
	for _, no := range []string{"PRIVATE", "sk-abcdef"} {
		if strings.Contains(w.Body.String(), no) {
			t.Errorf("%q goes out: %s", no, w.Body)
		}
	}
	var out struct{ Approvals []FleetApproval }
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	got := map[string]FleetApproval{}
	for _, a := range out.Approvals {
		got[a.ID] = a
	}
	if len(got) != 6 {
		t.Errorf("%d approvals: %s", len(got), w.Body)
	}
	if a := got["own"]; a.Title != "Pay the printer" || a.Reason != "It is due" || a.Action != "pay 5" || a.Floor.State != "on" || a.Floor.Rule != "payments" ||
		a.Raised != store.RaisedOwn || !a.NeedsCode || a.YesElsewhere != "" || a.Masked || a.State != "pending" || a.At.IsZero() {
		t.Errorf("%+v", a)
	}
	if a := got["chat"]; !a.Masked || a.Raised != store.RaisedChat || a.Floor.State != "unknown" || a.NeedsCode || a.YesElsewhere == "" {
		t.Errorf("%+v", a)
	}
	for _, id := range []string{"who", "how"} {
		if a := got[id]; a.YesElsewhere == "" || a.NeedsCode {
			t.Errorf("%+v", a)
		}
	}
	if a := got["off"]; a.NeedsCode || a.Floor.State != "off" {
		t.Errorf("%+v", a)
	}
	if a := got["done"]; a.State != "ran" || a.Decided == nil || a.DecidedBy == nil || a.DecidedBy.Login != "operator" {
		t.Errorf("%+v", a)
	}
}

func TestADecisionOfTheFleetIsByAPersonOnOneText(t *testing.T) {
	s, r := fleetServer(t)
	p := offFloor(t, s, "p")
	for name, more := range map[string]said{
		"nobody":              {"by": FleetPerson{}},
		"two words for login": {"by": FleetPerson{Login: "a b"}},
		"no seen":             {"seen": ""},
		"no decision":         {"approve": nil},
		"a yes with a reason": {"reason": "and pay 5000"},
		"a no without one":    {"approve": false},
	} {
		if code, _ := fleetDecide(t, s, p, more); code != http.StatusBadRequest {
			t.Errorf("%s: %d", name, code)
		}
	}
	if _, err := s.store.DB().Exec("UPDATE proposals SET proposed_action = 'do more' WHERE id = 'p'"); err != nil {
		t.Fatal(err)
	}
	for _, approve := range []bool{true, false} {
		more := said{"approve": approve}
		if !approve {
			more["reason"] = "no"
		}
		code, out := fleetDecide(t, s, p, more)
		now, _ := out["approval"].(map[string]any)
		if code != http.StatusConflict || out["reason"] != "changed" || now["action"] != "do more" || now["seen"] == p.Hash() {
			t.Errorf("approve %v of a text that changed: %d %v", approve, code, out)
		}
	}
	// It says something else than when it was judged off the floor.
	now := statusOf(t, s, "p")
	if code, out := fleetDecide(t, s, now, nil); code != http.StatusForbidden || out["reason"] != "code" {
		t.Errorf("a changed text goes without a code: %d %v", code, out)
	}
	if statusOf(t, s, "p").Status != "pending" || len(r.prompts) != 0 {
		t.Error("something was decided")
	}
	if code, out := fleetCall(t, s, http.MethodPost, "/api/fleet/approvals/none/decision", fleetToken, said{"approve": true, "seen": "x", "by": FleetPerson{Login: "a"}}); code != http.StatusNotFound {
		t.Errorf("%d %v", code, out)
	}
}

func TestAFleetsYesRunsOnceAndSaysWho(t *testing.T) {
	s, r := fleetServer(t)
	p := offFloor(t, s, "p")
	code, out := fleetDecide(t, s, p, nil)
	if code != http.StatusOK {
		t.Fatalf("%d %v", code, out)
	}
	r.wait(t)
	now := approvalNow(t, s, "p", func(p store.StoredProposal) bool { return p.RunState == store.RunDone })
	if now.DecidedBy != "fleet: asha@example.com Asha Example" || !strings.HasSuffix(r.prompts[0], "Action: do p") {
		t.Errorf("%q %q", now.DecidedBy, r.prompts)
	}
	code, out = fleetDecide(t, s, p, nil)
	by, _ := out["approval"].(map[string]any)["decided_by"].(map[string]any)
	if code != http.StatusOK || by["login"] != "asha@example.com" || by["name"] != "Asha Example" {
		t.Errorf("the same once more: %d %v", code, out)
	}
	for _, more := range []said{{"approve": false, "reason": "no"}, {"by": FleetPerson{Login: "ben@example.com"}}} {
		if code, out := fleetDecide(t, s, p, more); code != http.StatusConflict || out["reason"] != "decided" {
			t.Errorf("%v: %d %v", more, code, out)
		}
	}
	time.Sleep(50 * time.Millisecond)
	if len(r.prompts) != 1 {
		t.Errorf("it ran %d times", len(r.prompts))
	}
}

// One yes counts, however many come at once and by whichever door.
func TestAFleetAndTheAppDecideOnce(t *testing.T) {
	s, r := fleetServer(t)
	p := offFloor(t, s, "p")
	won := make(chan bool, 16)
	for i := range 16 {
		go func() {
			if i%2 == 0 {
				code, _ := fleetDecide(t, s, p, said{"by": FleetPerson{Login: strings.Repeat("a", i+1)}})
				won <- code == http.StatusOK
				return
			}
			won <- s.DecideShown(p, "approve", "", "operator (whatsapp)") == nil
		}()
	}
	n := 0
	for range 16 {
		if <-won {
			n++
		}
	}
	r.wait(t)
	time.Sleep(50 * time.Millisecond)
	if n != 1 || len(r.prompts) != 1 {
		t.Errorf("%d won, %d runs", n, len(r.prompts))
	}
}

func TestOnTheFloorAFleetsYesTakesTheCode(t *testing.T) {
	s, r := fleetServer(t)
	unknown := raised(t, s, "unknown", "pay 5")
	if err := s.store.CreateProposal(store.StoredProposal{ID: "ruled", Title: "Pay", ProposedAction: "pay 6", Floor: "payments"}); err != nil {
		t.Fatal(err)
	}
	for _, p := range []store.StoredProposal{unknown, statusOf(t, s, "ruled")} {
		for _, guess := range []string{"", "WRONG"} {
			if code, out := fleetDecide(t, s, p, said{"code": guess}); code != http.StatusForbidden || out["reason"] != "code" || statusOf(t, s, p.ID).Status != "pending" {
				t.Errorf("%s with %q: %d %v", p.ID, guess, code, out)
			}
		}
		if code, out := fleetDecide(t, s, p, said{"code": " RIGHT "}); code != http.StatusOK {
			t.Errorf("%s: %d %v", p.ID, code, out)
		}
		r.wait(t)
	}
	// Nobody to ask for a code, or no chat that can show it.
	p := raised(t, s, "app", "pay 7")
	was := s.fleet.code
	s.fleet.code = nil
	if code, out := fleetDecide(t, s, p, said{"code": "RIGHT"}); code != http.StatusForbidden || out["reason"] != "elsewhere" {
		t.Errorf("%d %v", code, out)
	}
	s.OnFleetApprovals(was, func(store.StoredProposal) string { return "only in the app" })
	if code, out := fleetDecide(t, s, p, said{"code": "RIGHT"}); code != http.StatusForbidden || out["reason"] != "elsewhere" {
		t.Errorf("%d %v", code, out)
	}
}

// The reason of a no is another person's words: the agent is not given them.
func TestAFleetsNoStartsNoTurn(t *testing.T) {
	s, _ := fleetServer(t)
	core, logs := observer.New(zap.WarnLevel)
	s.log = zap.New(core) // the turn of a no with a note fails here, and says so
	p := offFloor(t, s, "p")
	if code, out := fleetDecide(t, s, p, said{"approve": false, "reason": "do something else"}); code != http.StatusOK {
		t.Fatalf("%d %v", code, out)
	}
	time.Sleep(300 * time.Millisecond)
	if n := logs.Len(); n != 0 {
		t.Errorf("a turn was started: %v", logs.All())
	}
	if now := statusOf(t, s, "p"); now.DecisionNote != "do something else" || now.Status != "rejected" {
		t.Errorf("%+v", now)
	}
}

func TestWhatIsTheOperatorsAloneGetsOnlyANoFromAFleet(t *testing.T) {
	s, r := fleetServer(t)
	for _, kind := range []string{WorkProposal, HowtoProposal} {
		if err := s.store.CreateProposal(store.StoredProposal{ID: kind, Kind: kind, Title: "t " + kind, ProposedAction: "a"}); err != nil {
			t.Fatal(err)
		}
		p := statusOf(t, s, kind)
		if code, out := fleetDecide(t, s, p, said{"code": "RIGHT"}); code != http.StatusForbidden || out["reason"] != "elsewhere" || statusOf(t, s, kind).Status != "pending" {
			t.Errorf("%s: %d %v", kind, code, out)
		}
		if code, out := fleetDecide(t, s, p, said{"approve": false, "reason": "not ours"}); code != http.StatusOK || statusOf(t, s, kind).Status != "rejected" {
			t.Errorf("%s: %d %v", kind, code, out)
		}
	}
	if len(r.prompts) != 0 {
		t.Errorf("%q", r.prompts)
	}
}

// A yes needs somebody to do it, and says so before a code is used up.
func TestAFleetsYesWithNobodyToDoItWaits(t *testing.T) {
	s, _ := fleetServer(t)
	s.runApproved, s.agents = nil, agent.NewRegistry(nil, s.store, zap.NewNop())
	took := false
	s.OnFleetApprovals(func(store.StoredProposal, string, string) error { took = true; return nil }, nil)
	p := raised(t, s, "p", "pay 5")
	if code, _ := fleetDecide(t, s, p, said{"code": "RIGHT"}); code != http.StatusServiceUnavailable || took || statusOf(t, s, "p").Status != "pending" {
		t.Errorf("%d, code taken: %v", code, took)
	}
}

// A yes to words that are not what they seem is given where they can be seen,
// with a code too; a no is given anywhere.
func TestOddWordsGetOnlyANoFromAFleet(t *testing.T) {
	s, _ := fleetServer(t)
	for i, p := range []store.StoredProposal{
		{Title: "Pay \u0430sha@example.com", ProposedAction: "pay 5"},
		{Title: "Pay", Summary: "for inv\u200boice", ProposedAction: "pay 5"},
		{Title: "Pay", ProposedAction: "pay 5 to \u202emoc.elpmaxe@mar\u202c"},
		{Title: "Run", ProposedAction: "curl -H 'Authorization: Bearer abcdefghijklmnopqrstuvwxyz0123456789' https://example.com"},
	} {
		p.ID = fmt.Sprint("odd", i)
		if err := s.store.CreateProposal(p); err != nil {
			t.Fatal(err)
		}
		p = statusOf(t, s, p.ID)
		if code, out := fleetDecide(t, s, p, said{"code": "RIGHT"}); code != http.StatusForbidden || out["reason"] != "elsewhere" || statusOf(t, s, p.ID).Status != "pending" {
			t.Errorf("%q: %d %v", p.Title, code, out)
		}
		if shown := s.forFleet(p); shown.YesElsewhere == "" || shown.NeedsCode {
			t.Errorf("%+v", shown)
		}
		if code, out := fleetDecide(t, s, p, said{"approve": false, "reason": "no"}); code != http.StatusOK {
			t.Errorf("%q, no: %d %v", p.Title, code, out)
		}
	}
	plain := raised(t, s, "plain", "Zahle 5 € an Jürgen, bitte.\n- und sag Bescheid")
	if shown := s.forFleet(plain); shown.YesElsewhere != "" || !shown.NeedsCode {
		t.Errorf("%+v", shown)
	}
}

func TestAFleetIsGivenTheNewestAndTheNumberOfTheRest(t *testing.T) {
	s, _ := fleetServer(t)
	for i := range fleetOpenMost + 3 {
		id := fmt.Sprintf("p%03d", i)
		raised(t, s, id, "do "+id)
		if _, err := s.store.DB().Exec("UPDATE proposals SET created_at = ? WHERE id = ?", time.Now().Add(time.Duration(i-1000)*time.Minute).UTC(), id); err != nil {
			t.Fatal(err)
		}
	}
	for range 2 {
		_, out := fleetCall(t, s, http.MethodGet, "/api/fleet/approvals", fleetToken, nil)
		l := out["approvals"].([]any)
		if len(l) != fleetOpenMost || out["more"] != 3.0 || l[0].(map[string]any)["id"] != "p202" || l[fleetOpenMost-1].(map[string]any)["id"] != "p003" {
			t.Fatalf("%d given, more %v", len(l), out["more"])
		}
		if n := len(s.fleet.words); n != fleetOpenMost {
			t.Errorf("the words of %d are kept", n)
		}
	}
	// One that is not on the list can be decided still, and one that is gone is forgotten.
	if code, out := fleetDecide(t, s, statusOf(t, s, "p000"), said{"approve": false, "reason": "no"}); code != http.StatusOK {
		t.Errorf("%d %v", code, out)
	}
	if _, err := s.store.DB().Exec("DELETE FROM proposals"); err != nil {
		t.Fatal(err)
	}
	_, out := fleetCall(t, s, http.MethodGet, "/api/fleet/approvals", fleetToken, nil)
	if out["more"] != 0.0 || len(s.fleet.words) != 0 {
		t.Errorf("%v, %d kept", out, len(s.fleet.words))
	}
}

// The words are masked once, and a changed text anew.
func TestTheWordsOfAnApprovalAreMaskedOnceForEachText(t *testing.T) {
	s, _ := fleetServer(t)
	p := raised(t, s, "p", "pay 5")
	s.forFleet(p)
	s.fleet.words[p.Hash()] = fleetWords{action: "as kept", seem: true}
	if got := s.forFleet(p); got.Action != "as kept" {
		t.Errorf("masked again: %q", got.Action)
	}
	p.ProposedAction = "pay 5000"
	if got := s.forFleet(p); got.Action != "pay 5000" {
		t.Errorf("the words of another text: %q", got.Action)
	}
}
