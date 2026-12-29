package ledger

import (
	"errors"
	"slices"
	"testing"
	"time"
)

func TestAProjectIsAddedWholeOrNot(t *testing.T) {
	db := open(t)
	if _, err := db.sql.Exec(`CREATE TRIGGER no BEFORE UPDATE OF brief ON projects BEGIN SELECT RAISE(ABORT, 'no'); END`); err != nil {
		t.Fatal(err)
	}
	p := Project{ID: "shop", Repo: "shop", PlanPath: "plan.yaml", Base: "main", Created: t0, Updated: t0}
	l := []Contact{{Role: "owner", Login: "ada@example.com"}}
	if err := db.AddProject(p, l, "Count."); err == nil {
		t.Fatal("no error")
	}
	if _, err := db.Project("shop"); !errors.Is(err, ErrNoProject) {
		t.Fatalf("half of it is there: %v", err)
	}
	if _, err := db.sql.Exec(`DROP TRIGGER no`); err != nil {
		t.Fatal(err)
	}
	if err := db.AddProject(p, l, "Count."); err != nil {
		t.Fatal(err)
	}
	if got, err := db.ProjectPeople("shop"); err != nil || got.Brief != "Count." || len(got.Contacts) != 1 || got.New != 0 {
		t.Errorf("%+v %v", got, err)
	}
}

func TestDueChatsAreThoseDueLongestFirst(t *testing.T) {
	db := open(t)
	for i, due := range []int{30, 10, 20, 10, 90} { // the first was tried, and is due again
		p := RequestPerson{Login: "ada@example.com", Email: "ada@example.com", At: t0, Chat: ChatWaits, Due: t0.Add(time.Duration(due) * time.Second)}
		if _, _, err := db.AddRequest(Request{Kind: "question", Title: "x", Created: t0, State: RequestOpen, People: []RequestPerson{p}}, 0, "question", t0); err != nil {
			t.Fatal(i, err)
		}
	}
	l, err := db.DueChats(t0.Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	var got []int64
	for _, p := range l {
		got = append(got, p.Request)
	}
	if want := []int64{2, 4, 3, 1}; !slices.Equal(got, want) {
		t.Errorf("%v, want %v", got, want)
	}
}
