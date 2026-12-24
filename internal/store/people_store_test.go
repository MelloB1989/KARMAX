package store

import (
	"errors"
	"testing"
	"time"
)

func newPerson(t *testing.T, s *Store, name, role string) Person {
	t.Helper()
	p, err := s.CreatePerson(Person{Name: name, Role: role})
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestAHandleHasOneOwner(t *testing.T) {
	s := newTestStore(t)
	a, b := newPerson(t, s, "Asha", "colleague"), newPerson(t, s, "Bo", "outsider")
	h := PersonHandle{Channel: "slack", Account: "team-1", ID: "U1", PersonID: a.ID, Verified: "operator"}
	if err := s.LinkHandle(h); err != nil {
		t.Fatal(err)
	}
	if err := s.LinkHandle(h); err != nil {
		t.Errorf("linking the same handle to the same person again: %v", err)
	}
	h.PersonID = b.ID
	if err := s.LinkHandle(h); !errors.Is(err, ErrHandleTaken) {
		t.Errorf("a second owner was accepted: %v", err)
	}
	// The same id on another account is another handle.
	h.Account = "team-2"
	if err := s.LinkHandle(h); err != nil {
		t.Errorf("the same id on another account: %v", err)
	}
	got, ok, err := s.HandleOwner("slack", "team-1", "U1")
	if err != nil || !ok || got.PersonID != a.ID || got.Verified != "operator" {
		t.Errorf("owner: %+v %v %v", got, ok, err)
	}
	if err := s.LinkHandle(PersonHandle{Channel: "slack", ID: "U9", PersonID: "nobody"}); !errors.Is(err, ErrNoPerson) {
		t.Errorf("a handle of nobody was accepted: %v", err)
	}
}

func TestAMovedHandleLeavesItsHistoryWithTheOldOwner(t *testing.T) {
	s := newTestStore(t)
	a, b := newPerson(t, s, "Asha", "colleague"), newPerson(t, s, "Bo", "outsider")
	t0 := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	if err := s.LinkHandle(PersonHandle{Channel: "whatsapp", ID: "15550001111", PersonID: a.ID, Since: t0}); err != nil {
		t.Fatal(err)
	}
	if ok, err := s.UnlinkHandle("whatsapp", "", "15550001111", t0.AddDate(0, 1, 0)); err != nil || !ok {
		t.Fatalf("unlink: %v %v", ok, err)
	}
	if err := s.LinkHandle(PersonHandle{Channel: "whatsapp", ID: "15550001111", PersonID: b.ID, Since: t0.AddDate(0, 2, 0)}); err != nil {
		t.Fatal(err)
	}
	for at, want := range map[time.Time]string{
		t0.AddDate(0, 0, 5): a.ID,
		t0.AddDate(0, 1, 5): "",
		t0.AddDate(0, 3, 0): b.ID,
	} {
		got, err := s.HandleOwnerAt("whatsapp", "", "15550001111", at)
		if err != nil || got != want {
			t.Errorf("owner at %s = %q, %v; want %q", at, got, err, want)
		}
	}
	hist, err := s.HandleHistory("whatsapp", "", "15550001111")
	if err != nil || len(hist) != 2 || hist[0].PersonID != a.ID || hist[0].Until == nil || hist[1].Until != nil {
		t.Errorf("history: %+v %v", hist, err)
	}
	if ok, err := s.UnlinkHandle("whatsapp", "", "15550009999", t0); err != nil || ok {
		t.Errorf("unlinking a handle nobody has: %v %v", ok, err)
	}
}

func TestNamesakesAreTwoPeople(t *testing.T) {
	s := newTestStore(t)
	a, b := newPerson(t, s, "Asha", "colleague"), newPerson(t, s, "Asha", "outsider")
	if a.ID == b.ID {
		t.Fatal("one id for two people")
	}
	for _, c := range []string{"acme", "globex", "acme"} {
		if err := s.AddPersonCompany(a.ID, c); err != nil {
			t.Fatal(err)
		}
	}
	all, err := s.ListPeople()
	if err != nil || len(all) != 2 {
		t.Fatalf("%+v %v", all, err)
	}
	got, ok, err := s.GetPerson(a.ID)
	if err != nil || !ok || len(got.Companies) != 2 {
		t.Errorf("companies: %+v %v %v", got, ok, err)
	}
	if err := s.SetPersonRole(b.ID, "operator"); err != nil {
		t.Fatal(err)
	}
	if got, _, _ := s.GetPerson(b.ID); got.Role != "operator" {
		t.Errorf("role = %q", got.Role)
	}
	if err := s.SetPersonRole("nobody", "operator"); !errors.Is(err, ErrNoPerson) {
		t.Errorf("a role for nobody: %v", err)
	}
}

func TestAProposalJoinsNothingUntilConfirmed(t *testing.T) {
	s := newTestStore(t)
	a := newPerson(t, s, "Asha", "colleague")
	p := PersonProposal{Channel: "slack", ID: "U1", PersonID: a.ID, Name: "Asha", Reason: "same name"}
	for range 2 {
		if err := s.ProposeHandle(p); err != nil {
			t.Fatal(err)
		}
	}
	open, err := s.ListPeopleProposals()
	if err != nil || len(open) != 1 {
		t.Fatalf("asked twice, or not at all: %+v %v", open, err)
	}
	if _, ok, _ := s.HandleOwner("slack", "", "U1"); ok {
		t.Fatal("a proposal joined the handle")
	}
	if _, err := s.ConfirmPeopleProposal(open[0].Key, "confirmed"); err != nil {
		t.Fatal(err)
	}
	if got, ok, _ := s.HandleOwner("slack", "", "U1"); !ok || got.PersonID != a.ID || got.Verified != "confirmed" {
		t.Errorf("not joined: %+v %v", got, ok)
	}
	if _, err := s.ConfirmPeopleProposal(open[0].Key, "confirmed"); !errors.Is(err, ErrNoProposal) {
		t.Errorf("confirmed twice: %v", err)
	}

	p.ID = "U2"
	if err := s.ProposeHandle(p); err != nil {
		t.Fatal(err)
	}
	open, _ = s.ListPeopleProposals()
	if err := s.RejectPeopleProposal(open[0].Key); err != nil {
		t.Fatal(err)
	}
	if err := s.ProposeHandle(p); err != nil {
		t.Fatal(err)
	}
	if open, _ = s.ListPeopleProposals(); len(open) != 0 {
		t.Errorf("a refused proposal was asked again: %+v", open)
	}
}

func TestConfirmingAProposalForATakenHandleFails(t *testing.T) {
	s := newTestStore(t)
	a, b := newPerson(t, s, "Asha", "colleague"), newPerson(t, s, "Asha", "outsider")
	if err := s.ProposeHandle(PersonProposal{Channel: "slack", ID: "U1", PersonID: a.ID}); err != nil {
		t.Fatal(err)
	}
	if err := s.LinkHandle(PersonHandle{Channel: "slack", ID: "U1", PersonID: b.ID}); err != nil {
		t.Fatal(err)
	}
	open, _ := s.ListPeopleProposals()
	if _, err := s.ConfirmPeopleProposal(open[0].Key, "confirmed"); !errors.Is(err, ErrHandleTaken) {
		t.Errorf("got %v", err)
	}
	if open, _ = s.ListPeopleProposals(); len(open) != 1 {
		t.Error("a failed confirm closed the proposal")
	}
}

func TestExternalForMemberLooksUpByMember(t *testing.T) {
	s := newTestStore(t)
	for _, m := range []Member{
		{ExternalKind: "slack", ExternalID: "U1", Member: "asha", Org: "acme"},
		{ExternalKind: "slack", ExternalID: "U2", Member: "asha", Org: "globex"},
		{ExternalKind: "jira", ExternalID: "J1", Member: "bo"},
		{ExternalKind: "slack", ExternalID: "U3", Member: "cy"},
	} {
		if err := s.MapMember(m); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range []struct {
		org, member, want string
	}{
		{"acme", "asha", "U1"}, {"globex", "asha", "U2"}, {"acme", "cy", "U3"},
		{"initech", "asha", ""}, {"acme", "bo", ""}, {"acme", "U1", ""},
	} {
		got, ok, err := s.ExternalForMember("slack", c.org, c.member)
		if err != nil || got != c.want || ok != (c.want != "") {
			t.Errorf("%s/%s = %q %v %v, want %q", c.org, c.member, got, ok, err, c.want)
		}
	}
}

// The binary before this version knows none of these tables, and one from
// before left_at names its columns: both must go on working on a migrated
// database, and what they wrote must still be read.
func TestAnOlderBinaryWorksOnAMigratedDatabase(t *testing.T) {
	s := newTestStore(t)
	left := time.Now().Add(-time.Hour)
	gone := newPerson(t, s, "Asha", "colleague")
	if err := s.SetPersonLeft(gone.ID, &left); err != nil {
		t.Fatal(err)
	}
	// As the older binary writes and reads.
	if _, err := s.db.Exec(`INSERT INTO people (id, name, role, member, created_at) VALUES ('p-old', 'Ram', 'operator', '', ?)`, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM people WHERE role = 'colleague'`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("%d %v", n, err)
	}
	if err := s.MapMember(Member{ExternalKind: "slack", ExternalID: "U0OLD", Member: "old"}); err != nil {
		t.Fatal(err)
	}
	if m, ok, err := s.MemberByExternal("slack", "U0OLD"); err != nil || !ok || m.Member != "old" {
		t.Fatalf("%+v %v %v", m, ok, err)
	}
	// Back on this one, migrating again.
	peopleReady.Delete(s)
	if p, ok, err := s.GetPerson("p-old"); err != nil || !ok || p.Left != nil || p.Gone(time.Now()) {
		t.Errorf("%+v %v %v", p, ok, err)
	}
	if p, ok, err := s.GetPerson(gone.ID); err != nil || !ok || !p.Gone(time.Now()) || p.Gone(left.Add(-time.Minute)) {
		t.Errorf("%+v %v %v", p, ok, err)
	}
}
