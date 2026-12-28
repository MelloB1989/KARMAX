package api

import (
	"fmt"
	"math/rand/v2"
	"net/http"
	"strings"
	"testing"
	"time"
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
	if code, out := fleetDecide(t, s, p, said{"approve": false, "reason": strings.Repeat("é", 1001)}); code != http.StatusBadRequest || !strings.Contains(fmt.Sprint(out["error"]), "1,000") {
		t.Fatalf("%d %v", code, out)
	}
	if now := statusOf(t, s, "p"); now.Status != "pending" {
		t.Fatal(now.Status)
	}
	reason := strings.Repeat("é", 1000)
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
		if took > time.Second {
			t.Errorf("reading %d took %s", i+1, took)
		}
	}
}
