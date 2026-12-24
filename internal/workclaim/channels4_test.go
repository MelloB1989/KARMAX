package workclaim

import (
	"fmt"
	"strings"
	"testing"

	"github.com/MelloB1989/karmax/internal/work"
)

// A field that a deletion changed keeps the change; one that the desk changed
// or dropped keeps the desk's.
func TestADeletionsChangeOutlivesTheDesksWriting(t *testing.T) {
	got, err := withChanges(`{"about":"the code","not":{"a":1,"b":2},"text":"the code"}`,
		`{"about":"[deleted]","not":{"b":2,"a":1},"text":"[deleted]"}`, `{"about":"the code","not":{"a":3},"say":"x"}`)
	if want := `{"about":"[deleted]","not":{"a":3},"say":"x"}`; err != nil || got != want {
		t.Errorf("%s, %v, want %s", got, err, want)
	}
}

// A message deleted after its delivery was read, and before it is given, is
// given without the deleted words.
func TestWhatIsDeletedJustBeforeTheGivingIsNotGiven(t *testing.T) {
	r := newRig(t)
	r.Desk = New(r.rec, r.st, Options{Hands: r, Now: r.clock.Now, Busy: func(work.Owner, string) bool {
		reviewDelete(t, r, "e2")
		return false
	}})
	it := r.owned("e1", main_)
	r.Arrived(t.Context(), Arrival{Event: "e2", Item: it.ID, What: reviewSecret, Handler: task})
	if len(r.given) != 1 {
		t.Fatalf("given: %s", r.to())
	}
	if got := fmt.Sprintf("%+v", r.given[0]); strings.Contains(got, "4471B") {
		t.Errorf("deleted, and given: %s", got)
	}
}
