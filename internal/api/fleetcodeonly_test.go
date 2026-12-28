package api

import (
	"errors"
	"fmt"
	"math/rand/v2"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/store"
)

// A press for the code may come when no code is needed any more: it is no yes.
func TestAskingForACodeIsNeverTheYes(t *testing.T) {
	s, r := fleetServer(t)
	p := offFloor(t, s, "p")
	for _, more := range []said{{"code_only": true, "approve": nil}, {"code_only": true}} {
		code, out := fleetDecide(t, s, p, more)
		if now := statusOf(t, s, "p"); now.Status != "pending" || len(r.prompts) != 0 {
			t.Fatalf("%v is a yes: %s", more, now.Status)
		}
		if code != http.StatusOK || out["code"] != "not_needed" {
			t.Errorf("%v: %d %v", more, code, out)
		}
	}
}

func TestTheReasonOfANoHasALimit(t *testing.T) {
	s, _ := fleetServer(t)
	p := offFloor(t, s, "p")
	for _, long := range []string{strings.Repeat("é", 1001), strings.Repeat("😀", 500) + "a"} { // counted as the app does
		if code, out := fleetDecide(t, s, p, said{"approve": false, "reason": long}); code != http.StatusBadRequest || !strings.Contains(fmt.Sprint(out["error"]), "1,000") {
			t.Fatalf("%d %v", code, out)
		}
	}
	if now := statusOf(t, s, "p"); now.Status != "pending" {
		t.Fatal(now.Status)
	}
	reason := strings.Repeat("é", 500) + strings.Repeat("😀", 250)
	code, out := fleetDecide(t, s, p, said{"approve": false, "reason": reason})
	if a, _ := out["approval"].(map[string]any); code != http.StatusOK || a["note"] != reason {
		t.Errorf("%d %v", code, out)
	}
}

// Every fleetd reads the list every few seconds.
func TestManyLongReasonsAreListedFast(t *testing.T) {
	s, _ := fleetServer(t)
	random := rand.New(rand.NewPCG(1, 2))
	for i := range fleetDecidedMost {
		b := make([]byte, 60000)
		for j := range b {
			if b[j] = "ABCDEFGHJKLMNPQRSTUVWXYZ23456789"[random.IntN(32)]; j%9 == 8 {
				b[j] = ' '
			}
		}
		id := fmt.Sprint("n", i)
		raised(t, s, id, "pay 6")
		if won, err := s.store.DecideProposalIfPending(id, "rejected", string(b), "fleet: asha@example.com"); err != nil || !won {
			t.Fatal(won, err)
		}
	}
	for i := range 2 {
		from := time.Now()
		if code, _ := fleetCall(t, s, http.MethodGet, "/api/fleet/approvals", fleetToken, nil); code != http.StatusOK {
			t.Fatal(code)
		}
		took := time.Since(from)
		t.Logf("reading %d: %s", i+1, took)
		// A third of a second; with -race on a busy machine some 4. Uncached and uncapped it was 19 without.
		if took > 10*time.Second {
			t.Errorf("reading %d took %s", i+1, took)
		}
	}
}

func TestARequestForACodeSaysWhatBecameOfIt(t *testing.T) {
	s, r := fleetServer(t)
	var asked []string
	var answer error = FleetCodeAsked("it is in the chat")
	where := ""
	s.OnFleetApprovals(func(_ store.StoredProposal, code, login string) error {
		asked = append(asked, code+"|"+login)
		return answer
	}, func(store.StoredProposal) string { return where })
	p := raised(t, s, "p", "pay 5")
	only := said{"code_only": true, "approve": nil}
	with := func(more said) said {
		out := said{}
		for _, m := range []said{only, more} {
			for k, v := range m {
				out[k] = v
			}
		}
		return out
	}

	code, out := fleetDecide(t, s, p, only)
	a, _ := out["approval"].(map[string]any)
	if code != http.StatusOK || out["code"] != "sent" || a["needs_code"] != true || a["code_only"] != true || a["state"] != "pending" {
		t.Errorf("%d %v", code, out)
	}
	if len(asked) != 1 || asked[0] != "|asha@example.com Asha Example" {
		t.Errorf("%q", asked)
	}

	for name, more := range map[string]said{"a no": {"approve": false}, "a no with a reason": {"approve": false, "reason": "no"}, "a code": {"code": "RIGHT"}} {
		if code, out := fleetDecide(t, s, p, with(more)); code != http.StatusBadRequest {
			t.Errorf("%s: %d %v", name, code, out)
		}
	}
	if code, out := fleetDecide(t, s, p, with(said{"seen": "other"})); code != http.StatusConflict || out["reason"] != "changed" {
		t.Errorf("another text: %d %v", code, out)
	}
	for _, answer = range []error{errors.New("not now"), nil} { // nil would be a yes
		if code, out := fleetDecide(t, s, p, only); code != http.StatusForbidden || out["reason"] != "code" {
			t.Errorf("%v: %d %v", answer, code, out)
		}
	}
	if where = "only there"; true {
		if code, out := fleetDecide(t, s, p, only); code != http.StatusForbidden || out["reason"] != "elsewhere" || out["error"] != where {
			t.Errorf("%d %v", code, out)
		}
	}
	if now := statusOf(t, s, "p"); now.Status != "pending" || len(r.prompts) != 0 {
		t.Fatalf("decided: %s", now.Status)
	}
	if code, _ := fleetDecide(t, s, p, said{"approve": false, "reason": "no"}); code != http.StatusOK {
		t.Fatal(code)
	}
	if code, out := fleetDecide(t, s, p, only); code != http.StatusConflict || out["reason"] != "decided" {
		t.Errorf("one that is decided: %d %v", code, out)
	}
}

// A secret in a reason is hidden, and so is the half of one at the cut.
func TestALongReasonKeptBeforeIsCut(t *testing.T) {
	s, _ := fleetServer(t)
	p := raised(t, s, "p", "pay 5")
	key := "sk-abcdefghijklmnopqrstuvwxyz123456"
	note := "export API_KEY=" + key + " " + strings.Repeat("a", 930) + " " + key + " end"
	if won, err := s.store.DecideProposalIfPending(p.ID, "rejected", note, "fleet: asha@example.com"); err != nil || !won {
		t.Fatal(won, err)
	}
	got := s.forFleet(statusOf(t, s, "p"))
	if len([]rune(got.Note)) > fleetReasonMost+1 || strings.Contains(got.Note, "sk-ab") || !got.Masked || !strings.HasSuffix(got.Note, "a …") {
		t.Errorf("%v %q", got.Masked, got.Note)
	}
}
