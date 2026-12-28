package server

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/ext"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
)

// Who may not decide a request is never asked it: not first, not after an hour, not after four, nor later.
func TestWhoIsExceptedIsNeverAsked(t *testing.T) {
	const ada, bob, cy, op = "ada@example.com", "bob@example.org", "cy@example.net", "op@example.com"
	for _, c := range []struct {
		except      string
		first, then string // who is asked at once, and in the end
		unheard     bool
	}{
		{``, ada, ada + " " + bob + " " + op, false},
		{ada, bob, bob + " " + op, false},
		{bob, ada, ada + " " + op, false},
		{"  OP@example.com ", ada, ada + " " + bob, true},
		{ada + `","` + bob, op, op, false},
	} {
		m := newRequestRig(t)
		m.contacts(ledger.Contact{Role: "owner", Name: "Ada", Login: ada}, ledger.Contact{Role: "owner_backup", Name: "Bob", Login: bob})
		r := m.ask(fmt.Sprintf(`{"to":"owner","kind":"approval","title":"Merge it?","except":[%q]}`, "@"))
		if got := m.asked(r.Request); got != ada {
			t.Fatalf("somebody unknown is excepted: %s", got)
		}
		body := `{"to":"owner","kind":"approval","title":"Merge it?"}`
		if c.except != "" {
			body = `{"to":"owner","kind":"approval","title":"Merge it?","except":["` + c.except + `"]}`
		}
		r = m.ask(body)
		if got := m.asked(r.Request); got != c.first {
			t.Errorf("%q: first %s", c.except, got)
		}
		for range 10 {
			m.at = m.at.Add(61 * time.Minute)
			m.step()
		}
		got := m.request(r.Request)
		var all []string
		for _, p := range got.People {
			all = append(all, p.Login)
		}
		slices.Sort(all)
		want := strings.Fields(c.then)
		slices.Sort(want)
		if !slices.Equal(all, want) || got.State != ledger.RequestOpen || !got.Next.IsZero() {
			t.Errorf("%q: in the end %q, next %s", c.except, all, got.Next)
		}
		if told := slices.ContainsFunc(m.told.told, func(s string) bool { return strings.Contains(s, "no operator whom it may ask") }); told != c.unheard {
			t.Errorf("%q: told %q", c.except, m.told.told)
		}
	}
	m := newRequestRig(t)
	m.contacts(ledger.Contact{Role: "owner", Name: "Cy", Email: cy}, ledger.Contact{Role: "owner_backup", Login: bob})
	if r := m.ask(`{"to":"owner","kind":"question","title":"x","except":["CY@example.net"]}`); m.asked(r.Request) != bob {
		t.Errorf("a contact with an email alone: %s", m.asked(r.Request))
	}
	for _, body := range []string{
		`{"to":"ada@example.com","kind":"question","title":"x","except":["ada@example.com"]}`,
		`{"to":"operator","kind":"question","title":"x","except":["op@example.com"]}`,
		`{"to":"owner","kind":"question","title":"x","except":[""]}`,
		`{"to":"owner","kind":"question","title":"x","except":["a\nb"]}`,
		`{"to":"owner","kind":"question","title":"x","except":["` + strings.Repeat(`a","`, maxExcept) + `a"]}`,
	} {
		if rec := m.api("POST", fleetapi.PathRequests, "full", body); rec.Code != 400 {
			t.Errorf("%.90s: %d %s", body, rec.Code, rec.Body)
		}
	}
}

func TestAnExtensionExceptsPeople(t *testing.T) {
	m := newRequestRig(t)
	x := ext.Request{Notice: ext.Notice{To: []string{"bob@example.org", "op@example.com"}, Title: "Merge it?", Key: "a"}, Kind: "approval", Except: []string{"Op@example.com"}}
	if err := m.q.ExtRequest("releases", x); err != nil {
		t.Fatal(err)
	}
	r, err := m.db.RequestByKey("x:releases:a")
	if err != nil {
		t.Fatal(err)
	}
	for range 10 {
		m.at = m.at.Add(61 * time.Minute)
		m.step()
	}
	if got := m.asked(r.ID); got != "bob@example.org" {
		t.Errorf("asked %s", got)
	}
	x.Key, x.Project, x.Role, x.To = "b", "shop", "owner", nil
	x.Except = []string{"bob@example.org"} // the only contact who uses it
	if err := m.q.ExtRequest("releases", x); err != nil {
		t.Fatal(err)
	}
	if r, err = m.db.RequestByKey("x:releases:b"); err != nil || m.asked(r.ID) != "op@example.com" {
		t.Errorf("%+v %v", r, err)
	}
	x.Key, x.Except = "c", []string{"bob@example.org", "op@example.com"}
	if err := m.q.ExtRequest("releases", x); !errors.Is(err, ext.ErrNobodyAsked) {
		t.Errorf("nobody left: %v", err)
	}
}
