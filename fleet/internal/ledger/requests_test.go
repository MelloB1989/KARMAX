package ledger

import (
	"errors"
	"testing"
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
