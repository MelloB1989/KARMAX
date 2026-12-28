package runtime

import (
	"slices"
	"testing"

	"github.com/MelloB1989/karmax/internal/identity"
	"github.com/MelloB1989/karmax/internal/policy"
	"github.com/MelloB1989/karmax/internal/store"
)

// The last operator taken out while KARMAX runs is told of, and the rule stays.
func TestTheLastOperatorTakenOutIsTold(t *testing.T) {
	rt, _ := criticalRuntime(t, policy.Default())
	p, err := rt.store.CreatePerson(store.Person{Name: "Op", Role: string(identity.RoleOperator)})
	if err != nil {
		t.Fatal(err)
	}
	if err := rt.store.LinkHandle(store.PersonHandle{PersonID: p.ID, Channel: "slack", ID: "U0OP"}); err != nil {
		t.Fatal(err)
	}
	if rt.people, err = identity.NewPeople(identity.ModeOn, identity.New("", nil), rt.store, rt.log); err != nil {
		t.Fatal(err)
	}
	told := func() bool {
		t.Helper()
		rt.checkOperatorSet()
		open, err := OpenSetupNotices(rt.store)
		if err != nil {
			t.Fatal(err)
		}
		return slices.Contains(open, operatorGone.body)
	}
	if told() {
		t.Error("told while there is one")
	}
	if err := rt.store.SetPersonRole(p.ID, "colleague"); err != nil {
		t.Fatal(err)
	}
	if !told() {
		t.Error("not told that nobody is left")
	}
	if err := rt.store.SetPersonRole(p.ID, string(identity.RoleOperator)); err != nil {
		t.Fatal(err)
	}
	if told() {
		t.Error("still told once there is one again")
	}
}
