package workclaim

// Review of one-owner (d8217265): each test fails where the code breaks what
// the change promises. Synthetic data only.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/work"
)

// The owner was given a question and took it up, then died: its promise is
// kept for good (ActorRow.kept is true once Took), so the person who asked is
// never answered by today's route.
func TestReviewAnOwnerThatTookAQuestionAndDiedLeavesThePersonUnanswered(t *testing.T) {
	r := oneRig(t)
	it := r.owned("e0", task)
	r.arrive(it, "q1", Arrival{Person: true, Chat: "conv:wa:g"})
	r.tick(time.Minute)
	r.tick(time.Minute) // given to the owner, which took it up
	if r.to() != "task t1 event" {
		t.Fatalf("given %s", r.to())
	}
	for range 24 { // the owner never answers
		r.tick(10 * time.Minute)
	}
	if len(r.routed) == 0 || r.Turn(t.Context(), "q1") != Acts {
		t.Errorf("four hours on, today's route still may not answer: routed %q, turn %s", r.routed, r.Turn(t.Context(), "q1"))
	}
}

// Somebody asks on a matter the operator took over, and the operator does not
// answer: the promise is held for good, and still is after they give it back.
func TestReviewAQuestionWhileTheOperatorHoldsIsNeverAnswered(t *testing.T) {
	r := oneRig(t)
	it := r.owned("e0", task)
	if _, err := r.Take(t.Context(), it.ID, "s1", work.Taken); err != nil {
		t.Fatal(err)
	}
	it, _ = r.rec.Get(t.Context(), it.ID)
	r.arrive(it, "q1", Arrival{Person: true, Chat: "conv:wa:g"})
	for range 12 {
		r.tick(10 * time.Minute)
	}
	if _, err := r.GiveBack(t.Context(), it.ID); err != nil {
		t.Fatal(err)
	}
	for range 12 {
		r.tick(10 * time.Minute)
	}
	if len(r.routed) == 0 || r.Turn(t.Context(), "q1") != Acts {
		t.Errorf("after two hours held and two given back, nobody may answer: routed %q, turn %s", r.routed, r.Turn(t.Context(), "q1"))
	}
}

// Speak is what keeps a question to one answer, and nothing but tests asks
// it: an owner that answers after today's route took over (or before the
// sweep notices it answered) sends a second answer.
func TestReviewNothingButTestsAsksWhoMayAnswer(t *testing.T) {
	var callers []string
	for _, dir := range []string{"../runtime", "../agent", "../tools/builtin", "../comms", "."} {
		files, _ := filepath.Glob(filepath.Join(dir, "*.go"))
		for _, f := range files {
			if strings.HasSuffix(f, "_test.go") {
				continue
			}
			b, err := os.ReadFile(f)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(b), ".Speak(") {
				callers = append(callers, f)
			}
		}
	}
	if len(callers) == 0 {
		t.Error("no send asks Desk.Speak: one answer per question is not enforced outside the tests")
	}
}

// One actor is switched off, news piles up, and it is switched on a week
// later: every lapsed promise of the week is routed at once, so today's route
// answers week-old messages.
func TestReviewSwitchingOneActorBackOnAnswersAWeekOldMessage(t *testing.T) {
	r := oneRig(t)
	it := r.owned("e0", task)
	r.fail["task t1"] = errBusy
	r.arrive(it, "old", Arrival{})
	r.one = false
	r.restart()
	r.tick(7 * 24 * time.Hour)
	r.one = true
	r.restart()
	r.tick(time.Minute)
	for _, x := range r.routed {
		if strings.HasPrefix(x, "old:") {
			t.Errorf("a week-old event was given to today's route to act on: %q", x)
		}
	}
}

// A question joined to the wrong matter and split off again: the stored row
// still says the first matter's owner acts, so that owner keeps the promise
// (and was told to answer), and today's route stays silent on a matter that
// nobody owns.
func TestReviewAQuestionSplitOffTheWrongMatterStaysWithItsOwner(t *testing.T) {
	r := oneRig(t)
	it := r.owned("e0", task)
	p, err := r.rec.Create(t.Context(), work.Event{ID: "w-q1", Title: "the lift", What: "message", Refs: []work.Ref{work.PRRef("acme/web", 2)},
		Arrival: work.Arrival{Chats: []string{work.ChatKey("conv:gchat:x")}}, At: r.clock.Now()}, nil)
	if err != nil || p.Item.ID != it.ID {
		t.Skipf("could not join the event to the matter: %v, %s vs %s", err, p.Item.ID, it.ID)
	}
	r.arrive(it, "q1", Arrival{Person: true, Chat: "conv:wa:g"})
	r.tick(time.Minute)
	r.tick(time.Minute)
	apart, err := r.rec.Split(t.Context(), it.ID, "w-q1", task)
	if err != nil {
		t.Fatal(err)
	}
	row, _ := r.Who("q1")
	if row.Item != apart.ID || r.Turn(t.Context(), "q1") != Acts {
		t.Errorf("split onto %s (owner %q), the row still says %s acts for %s; today's route: %s",
			apart.ID, named(apart.Owner), row.Owner, row.Item, r.Turn(t.Context(), "q1"))
	}
}
