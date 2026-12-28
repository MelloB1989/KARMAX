package store

import (
	"errors"
	"fmt"
	"testing"
	"time"
)

// livePeopleAsks walks one message to a person through its life, on any backend.
func livePeopleAsks(t *testing.T, s *Store) {
	now := time.Now().UTC().Truncate(time.Microsecond)
	ask := PeopleAsk{ID: "p1", Code: "A7K2", Key: "k1", Email: "asha@example.com", Text: "Ship it?", ChoicesJSON: `[{"id":"yes"}]`, CreatedAt: now, ReadTo: now}
	must := func(what string, err error) {
		t.Helper()
		if err != nil {
			t.Fatalf("%s: %v", what, err)
		}
	}
	live := func() int {
		t.Helper()
		rows, err := s.LivePeopleAsks(now)
		must("live", err)
		return len(rows)
	}
	must("create", s.CreatePeopleAsk(ask))
	other := ask
	other.ID, other.Code = "p2", "B7K2"
	if err := s.CreatePeopleAsk(other); !errors.Is(err, ErrPeopleAskKey) {
		t.Errorf("a taken key: %v", err)
	}
	other.Key, other.Code = "k2", "A7K2"
	if err := s.CreatePeopleAsk(other); !errors.Is(err, ErrPeopleAskCode) {
		t.Errorf("a taken code: %v", err)
	}

	for i, want := range []bool{true, false} { // the second holds a stale count
		if won, err := s.TryPeopleAsk("p1", 0, now); err != nil || won != want {
			t.Errorf("try %d: %v %v", i, won, err)
		}
	}
	must("not posted", s.PeopleAskNotPosted("p1", PeopleAskNoChat, "none"))
	if live() != 0 {
		t.Error("a person without a chat is worked on")
	}
	must("requeue", s.RequeuePeopleAsk("p1", now))
	must("posted", s.PeopleAskPosted("p1", "spaces/2", "users/2", "spaces/2/threads/1", "spaces/2/messages/1"))

	at := now.Add(1234567 * time.Microsecond)
	for i, want := range []bool{true, false} { // the first answer wins
		if won, err := s.AnswerPeopleAsk("p1", fmt.Sprintf("spaces/2/messages/a%d", i), "yes", "", at, now); err != nil || won != want {
			t.Errorf("answer %d: %v %v", i, won, err)
		}
	}
	// A message has one owner, whoever comes first; one that said nothing has none.
	if _, err := s.AnswerPeopleAsk("p1", "spaces/2/messages/a0", "no", "", at, now); !errors.Is(err, ErrPeopleMessageTaken) {
		t.Errorf("a message taken twice: %v", err)
	}
	for message, want := range map[string]bool{"spaces/2/messages/a0": false, "spaces/2/messages/a1": true} {
		for i := 0; i < 2; i++ {
			if given, err := s.GivePeopleMessage("spaces/2", message, now); err != nil || given != want {
				t.Errorf("give %s: %v %v", message, given, err)
			}
		}
	}
	if err := s.NotePeopleAsk("p1", "spaces/2/messages/a1", "x", at, now); !errors.Is(err, ErrPeopleMessageTaken) {
		t.Errorf("a message the agents have was taken: %v", err)
	}
	must("retry", s.RetryPeopleAnswer("p1", now))
	must("settle", s.SettlePeopleAnswer("p1", PeopleAnswerTaken, "Recorded"))
	a, err := s.PeopleAskByKey("k1")
	must("read", err)
	if a.State != PeopleAskSent || a.Tries != 1 || a.Choice != "yes" || a.AnswerState != PeopleAnswerTaken || a.Note != "Recorded" || !a.ReadTo.Equal(at) {
		t.Errorf("row %+v", a)
	}
	must("told", s.PeopleAskNoteTold("p1", a.NoteSeq))

	for i, want := range []bool{true, false} {
		if won, err := s.ClosePeopleAsk("k1", "Done", now); err != nil || won != want {
			t.Errorf("close %d: %v %v", i, won, err)
		}
	}
	if live() != 1 {
		t.Error("the closing line is not owed")
	}
	must("close told", s.PeopleAskCloseTold("p1"))
	if live() != 0 {
		t.Error("work left on a settled ask")
	}
}
