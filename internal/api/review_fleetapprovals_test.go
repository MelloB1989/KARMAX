package api

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/store"
)

// The operator's chat takes no plain yes to words that read as others than they
// are, or that it could not show. The fleet's list is to take none either.
func TestReviewAYesFromAFleetIsToWordsThatCouldBeSeen(t *testing.T) {
	for name, action := range map[string]string{
		"turned round":    "send the file to \u202emoc.elpmaxe@mar\u202c",
		"another script":  "give access to \u0430sha@example.com",
		"a masked secret": "run the export with Authorization: Bearer abcdefghijklmnopqrstuvwxyz0123456789",
	} {
		t.Run(name, func(t *testing.T) {
			s, _ := fleetServer(t)
			raised(t, s, "p1", action)
			if err := s.store.SetProposalFloor("p1", store.FloorOff); err != nil {
				t.Fatal(err)
			}
			p := statusOf(t, s, "p1")
			shown := s.forFleet(p)
			if code, _ := fleetDecide(t, s, p, nil); code == http.StatusOK {
				t.Errorf("yes without a code to %q, shown as %q, masked %v", p.ProposedAction, shown.Action, shown.Masked)
			}
		})
	}
}

// What a list costs, for the report: it is asked for every 5 seconds.
func TestReviewWhatAListCosts(t *testing.T) {
	s, _ := fleetServer(t)
	words := strings.Repeat("Ask ram@example.com for the report of the week. ", 60)
	for i := range 500 {
		raised(t, s, fmt.Sprint("p", i), words)
	}
	from := time.Now()
	if code, _ := fleetCall(t, s, http.MethodGet, "/api/fleet/approvals", fleetToken, nil); code != http.StatusOK {
		t.Fatal(code)
	}
	t.Logf("500 open approvals of %d bytes: %s", len(words), time.Since(from))
}
