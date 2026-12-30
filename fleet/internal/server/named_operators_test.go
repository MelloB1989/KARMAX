package server

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/config"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
)

const toOperators = `{"to":"operator","kind":"question","title":"Which shelf?","key":"%s"}`

func adm(i int) string { return fmt.Sprintf("adm%d@example.net", i) }

// eightAdmins has seven admins beside op@example.com, and gives the six that a list names: op and adm1 to adm5.
func eightAdmins(m *requestRig) (named []string) {
	m.t.Helper()
	named = []string{"OP@example.com"}
	for i := 1; i <= 7; i++ {
		if err := m.db.Tag(fleetapi.Device{Role: fleetapi.RoleAdmin, StableID: fmt.Sprint("dev-adm", i), Name: fmt.Sprint("adm", i), Login: adm(i), TaggedAt: m.at, TaggedBy: "operator"}); err != nil {
			m.t.Fatal(err)
		}
		if i <= 5 {
			named = append(named, adm(i))
		}
	}
	return named
}

func (m *requestRig) items(login string, unread bool) (n int) {
	m.t.Helper()
	l, err := m.db.Notifications(login, 0, 100)
	if err != nil {
		m.t.Fatal(err)
	}
	for _, x := range l {
		if !unread || x.Read.IsZero() {
			n++
		}
	}
	return n
}

const theSix = "adm1@example.net adm2@example.net adm3@example.net adm4@example.net adm5@example.net op@example.com"

func TestOnlyTheNamedOperatorsAreAskedAndReminded(t *testing.T) {
	m := newRequestRig(t)
	m.q.Clock.Operators = eightAdmins(m)
	r := m.ask(fmt.Sprintf(toOperators, "a"))
	if got := m.asked(r.Request); got != theSix {
		t.Fatalf("asked %s", got)
	}
	m.pass(12*time.Hour, nil)
	for _, x := range m.chat.sent {
		if x.Email == adm(6) || x.Email == adm(7) {
			t.Errorf("%s got %q", x.Email, x.Text)
		}
	}
	if m.items(adm(1), false) != 2 || m.items(adm(6), false)+m.items(adm(7), false) != 0 {
		t.Errorf("items: adm1 %d, adm6 %d, adm7 %d", m.items(adm(1), false), m.items(adm(6), false), m.items(adm(7), false))
	}
	// A project's contact who does not answer: the named ones are asked in the end.
	r = m.ask(approve)
	m.pass(5*time.Hour, nil)
	if got := m.asked(r.Request); strings.Contains(got, adm(6)) || strings.Contains(got, adm(7)) || !strings.Contains(got, adm(5)) {
		t.Errorf("escalated to %s", got)
	}
}

func TestWhoIsNamedNoMoreIsTakenOffWithoutAWord(t *testing.T) {
	m := newRequestRig(t)
	named := eightAdmins(m)
	a, b, c := m.ask(fmt.Sprintf(toOperators, "a")), m.ask(fmt.Sprintf(toOperators, "b")), m.ask(approve)
	if n := len(m.request(a.Request).People); n != 8 {
		t.Fatalf("%d asked before the list", n)
	}
	if _, err := m.q.answer(b.Request, adm(7), fleetapi.SurfaceApp, "", "The left one.", ""); err != nil {
		t.Fatal(err)
	}
	m.pass(6*time.Hour, nil) // to chats, to the operators for c, and into reminders
	if n := m.items(adm(6), true); n == 0 {
		t.Fatal("adm6 has nothing unread before the list")
	}
	m.q.Clock.Operators = named
	m.again() // the restart that reads the list
	sent, closed := len(m.chat.sent), len(m.chat.closed)
	m.step()
	if got := m.asked(a.Request); slices.Sorted(slices.Values(strings.Fields(got)))[0] != adm(1) || len(strings.Fields(got)) != 6 || strings.Contains(got, adm(7)) {
		t.Errorf("after the list: %s", got)
	}
	if got := m.asked(c.Request); !strings.Contains(got, "ada@example.com") || strings.Contains(got, adm(6)) || strings.Contains(got, adm(7)) {
		t.Errorf("the escalated one: %s", got)
	}
	if n := m.items(adm(6), true); n != 0 {
		t.Errorf("adm6 has %d unread yet", n)
	}
	if x := m.request(b.Request); x.State != ledger.RequestAnswered || x.Answer.By != adm(7) || len(x.People) != 8 {
		t.Errorf("the answer of before: %+v", x)
	}
	m.again()
	m.pass(26*time.Hour, nil)
	for _, x := range m.chat.sent[sent:] {
		if x.Email == adm(6) || x.Email == adm(7) {
			t.Errorf("%s got %q", x.Email, x.Text)
		}
	}
	if len(m.chat.closed) != closed {
		t.Errorf("words in a chat: %v", m.chat.closed[closed:])
	}
	if len(m.request(a.Request).People) != 6 {
		t.Errorf("asked in the end: %s", m.asked(a.Request))
	}
}

func TestWithNobodyLeftTheNamedAreAskedNow(t *testing.T) {
	m := newRequestRig(t)
	r := m.ask(fmt.Sprintf(toOperators, "a")) // of op alone
	eightAdmins(m)
	m.q.Clock.Operators = []string{adm(1)}
	m.step()
	if got := m.asked(r.Request); got != adm(1) {
		t.Errorf("asked %s", got)
	}
}

func TestOnlyTheNamedAnswerWhatTheOperatorsAreAsked(t *testing.T) {
	m := newRequestRig(t)
	eightAdmins(m)
	r := m.ask(fmt.Sprintf(toOperators, "a"))
	m.q.Clock.Operators = []string{adm(1), adm(2)}
	for _, when := range []string{"before the step", "after it"} {
		rec := m.do(opIP, "POST", answerPath(r.Request), `{"text":"The left one."}`)
		if rec.Code != 403 || !strings.Contains(rec.Body.String(), "requests.operators in fleet.yaml does not name you") {
			t.Errorf("%s: %d %s", when, rec.Code, rec.Body)
		}
		m.step()
	}
	m.q.Clock.Operators = []string{adm(1), "op@example.com"}
	r = m.ask(fmt.Sprintf(toOperators, "b"))
	if rec := m.do(opIP, "POST", answerPath(r.Request), `{"text":"The left one."}`); rec.Code != 200 {
		t.Errorf("a named one: %d %s", rec.Code, rec.Body)
	}
}

func TestNoneOfTheNamedIsAnAdmin(t *testing.T) {
	m := newRequestRig(t)
	eightAdmins(m)
	r := m.ask(fmt.Sprintf(toOperators, "a"))
	m.q.Clock.Operators = []string{"gone@example.net"}
	m.step()
	if n := len(m.request(r.Request).People); n != 8 {
		t.Errorf("%d are left", n)
	}
	rec := m.api("POST", fleetapi.PathRequests, "lead-token-shop", fmt.Sprintf(toOperators, "b"))
	if rec.Code != 400 || !strings.Contains(rec.Body.String(), "none of requests.operators") {
		t.Errorf("%d %s", rec.Code, rec.Body)
	}
}

func TestAProjectsOwnOperatorStaysAsked(t *testing.T) {
	m := newRequestRig(t)
	eightAdmins(m)
	m.contacts(ledger.Contact{Role: operatorRole, Name: "Bob", Login: "bob@example.org"})
	r := m.ask(fmt.Sprintf(toOperators, "a"))
	m.q.Clock.Operators = []string{adm(1)}
	m.step()
	if got := m.asked(r.Request); got != "bob@example.org" {
		t.Errorf("asked %s", got)
	}
}

// Without a list, and with one that names every admin, people get the same words at the same times.
func TestWithoutAListAllIsAsBefore(t *testing.T) {
	day := func(all bool) string {
		m := newRequestRig(t)
		m.at = time.Date(2030, 1, 7, 9, 0, 0, 0, time.UTC)
		m.q.Clock = config.Requests{QuietFrom: "21:00", QuietTo: "08:00", Zone: "UTC"}
		named := eightAdmins(m)
		if all {
			m.q.Clock.Operators = append(named, adm(6), adm(7))
		}
		var b strings.Builder
		m.ask(fmt.Sprintf(toOperators, "a"))
		m.ask(approve)
		m.pass(26*time.Hour, nil)
		for _, x := range m.chat.sent {
			fmt.Fprintf(&b, "%s %s %q\n", x.Email, x.Key, x.Text)
		}
		for i := 1; i <= 7; i++ {
			l, err := m.db.Notifications(adm(i), 0, 100)
			if err != nil {
				t.Fatal(err)
			}
			for _, x := range l {
				fmt.Fprintf(&b, "%s %s %q %q\n", x.Login, x.Key, x.Title, x.Body)
			}
		}
		return b.String()
	}
	if a, b := day(false), day(true); a != b || !strings.Contains(a, adm(7)) {
		t.Errorf("without a list:\n%s\nwith all in it:\n%s", a, b)
	}
}

// A request that asks nobody more: its asker hears that nobody can answer it, once.
func TestWhoAskedHearsThatNoneOfTheNamedIsAnAdmin(t *testing.T) {
	m := newRequestRig(t)
	eightAdmins(m)
	r := m.ask(fmt.Sprintf(toOperators, "a"))
	m.pass(6*time.Hour, nil)
	if x := m.request(r.Request); !x.Next.IsZero() {
		t.Fatalf("somebody is asked yet, at %s", x.Next)
	}
	m.told.told = nil
	m.q.Clock.Operators = []string{"gone@example.net"}
	m.again()
	m.pass(12*time.Hour, nil)
	if l := m.told.told; len(l) != 1 || !strings.Contains(l[0], "knows no operator whom it may ask") {
		t.Errorf("told %q", l)
	}
	if n := len(m.request(r.Request).People); n != 8 {
		t.Errorf("%d are left", n)
	}
}

// The named were not asked before the list, and a contact is left on the request: they are asked all the same.
func TestTheNamedAreAskedBesideAContactWhoIsLeft(t *testing.T) {
	m := newRequestRig(t)
	r := m.ask(approve)
	m.pass(6*time.Hour, nil)
	if got := m.asked(r.Request); !strings.Contains(got, "op@example.com") || !strings.Contains(got, "ada@example.com") {
		t.Fatalf("asked before the list: %s", got)
	}
	eightAdmins(m)
	m.q.Clock.Operators = []string{adm(1), adm(2)}
	m.again()
	m.step()
	m.step()
	got := m.asked(r.Request)
	if strings.Contains(got, "op@example.com") || !strings.Contains(got, adm(1)) || !strings.Contains(got, adm(2)) || !strings.Contains(got, "ada@example.com") {
		t.Errorf("asked %s", got)
	}
}

// A younger request still had somebody to ask when the list came: its asker hears it when that turn comes, and only then.
func TestWhoAskedLatelyHearsItOnceToo(t *testing.T) {
	m := newRequestRig(t)
	eightAdmins(m)
	r := m.ask(fmt.Sprintf(toOperators, "a"))
	if m.request(r.Request).Next.IsZero() {
		t.Fatal("nobody more is to be asked already")
	}
	m.q.Clock.Operators = []string{"gone@example.net"}
	m.again()
	m.pass(12*time.Hour, nil)
	if l := m.told.told; len(l) != 1 || !strings.Contains(l[0], "knows no operator whom it may ask") {
		t.Errorf("told %q", l)
	}
}
