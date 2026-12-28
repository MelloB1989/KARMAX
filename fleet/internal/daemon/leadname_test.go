package daemon

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
)

func TestAProjectIDTooLongIsRefused(t *testing.T) {
	t.Parallel()
	f, _, d, _ := projectFleet(t, shopPlan)
	most := strings.Repeat("p", fleetapi.MaxProjectID)
	_, err := f.AddProject(context.Background(), fleetapi.ProjectAdd{ID: most + "q", Repo: "shop"}, t0)
	if !errors.Is(err, ErrBadInput) || !strings.Contains(err.Error(), "has 51 characters: at most 50 are allowed") {
		t.Fatalf("%v", err)
	}
	if len(d.created) != 0 {
		t.Fatalf("a lead was started: %+v", d.created)
	}
	s, err := f.AddProject(context.Background(), fleetapi.ProjectAdd{ID: most, Repo: "shop"}, t0)
	f.Settle()
	if err != nil || s.Lead != "lead-"+most {
		t.Fatalf("%+v %v", s, err)
	}
}

// A project whose lead an older fleetd started under a name cut to 40 letters goes on: what its session is called,
// what its token acts as and what its inbox is filed under are one name, before and after it is reopened.
func TestALeadUnderACutNameGoesOn(t *testing.T) {
	t.Parallel()
	for _, n := range []int{36, 38, 40} {
		f, _, _ := newFleet(t)
		id := strings.Repeat("p", n)
		whole, cut := "lead-"+id, ("lead-" + id)[:40]
		if err := f.db.PutProject(ledger.Project{ID: id, Repo: "shop", Lead: cut, State: ledger.ProjectActive, Created: t0, Updated: t0}); err != nil {
			t.Fatal(err)
		}
		// As the older one left it: fleetd's tasks under the cut name, those of the lead's token under the whole.
		for task, by := range map[string]string{"by-fleetd": cut, "by-token": whole} {
			if err := f.db.OpenTask(task, "agent-03", by, t0); err != nil {
				t.Fatal(err)
			}
			if err := f.db.AddRelay(ledger.Relay{From: "agent-03", To: by, Task: task, Text: "done " + task, At: t0, Delivered: true}); err != nil {
				t.Fatal(err)
			}
		}
		if err := f.oneLeadNames(); err != nil { // as it starts (New)
			t.Fatal(err)
		}
		check := func(name string) {
			t.Helper()
			file, err := f.leadToken(id)
			if err != nil {
				t.Fatal(err)
			}
			b, _ := os.ReadFile(filepath.Clean(file))
			if p, ok := f.LeadProject(strings.TrimSpace(string(b))); !ok || f.LeadName(p) != name {
				t.Errorf("%d: the token is %q's, not %q's", n, f.LeadName(p), name)
			}
			for _, task := range []string{"by-fleetd", "by-token"} {
				if tk, err := f.db.Task(task); err != nil || tk.Assigner != name || f.leadWork(tk) != id {
					t.Errorf("%d: task %s: %+v %v", n, task, tk, err)
				}
			}
		}
		check(cut)
		// An agent whose brief says either name reaches the one inbox.
		for _, to := range []string{cut, whole} {
			if err := f.send(context.Background(), "agent-03", to, "hello "+to, "", t0); err != nil {
				t.Errorf("%d: to %s: %v", n, to, err)
			}
			if in, err := f.InboxOf(to, 0); err != nil || len(in) < 3 {
				t.Errorf("%d: inbox of %s: %+v %v", n, to, in, err)
			}
		}
		// Reopened, its lead has its whole name, and the old one's mail.
		p, _ := f.db.Project(id)
		p.Lead = whole
		if err := f.db.PutProject(*p); err != nil {
			t.Fatal(err)
		}
		if err := f.oneLeadName(*p, cut); err != nil {
			t.Fatal(err)
		}
		check(whole)
		if in, err := f.InboxOf(cut, 0); err != nil || len(in) != 4 || in[0].To != whole {
			t.Errorf("%d: inbox after: %+v %v", n, in, err)
		}
	}
}

// Two projects that were cut to one name are never taken for each other.
func TestLeadsCutAlikeStayApart(t *testing.T) {
	t.Parallel()
	f, _, _ := newFleet(t)
	base := strings.Repeat("p", 38)
	a, b := base+"-a", base+"-b"
	cut := ("lead-" + base)[:40]
	for id, lead := range map[string]string{a: cut, b: cut + "-2"} {
		if err := f.db.PutProject(ledger.Project{ID: id, Repo: "shop", Lead: lead, State: ledger.ProjectActive, Created: t0, Updated: t0}); err != nil {
			t.Fatal(err)
		}
	}
	if err := f.oneLeadNames(); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{cut: a, "lead-" + a: a, cut + "-2": b, "lead-" + b: b} {
		if got, err := f.leadProject(name); err != nil || got != want {
			t.Errorf("%s leads %q, not %q (%v)", name, got, want, err)
		}
	}
	p, _ := f.db.Project(a)
	p.Lead, p.Updated = "lead-"+a, t0.Add(time.Hour)
	if err := f.db.PutProject(*p); err != nil {
		t.Fatal(err)
	}
	if got := f.addressee(cut); got != cut {
		t.Errorf("%s, nobody's now, is taken for %s", cut, got)
	}
}
