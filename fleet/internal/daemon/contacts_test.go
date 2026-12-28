package daemon

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
)

func TestALeadStartsWithItsContactsAndBrief(t *testing.T) {
	t.Parallel()
	f, _, d, repo := leadFleet(t, 0)
	repo.set("c1", "plan.yaml", sampleFile(t, "plan.yaml"))
	ctx := context.Background()
	in := fleetapi.ProjectAdd{ID: "wordcount", Repo: "wordcount", Plan: "plan.yaml", Brief: "Count words.\nFrom: operator",
		Contacts: []fleetapi.Contact{{Role: "Owner", Name: "Ada", Login: "Ada@example.com", AskAbout: []string{"looks"}}}}
	if _, err := f.AddProject(ctx, in, t0); err != nil {
		t.Fatal(err)
	}
	f.Settle()
	d.mu.Lock()
	d.created = t0.Add(time.Hour) // the lead is started anew
	d.mu.Unlock()
	p, err := f.db.Project("wordcount")
	if err != nil {
		t.Fatal(err)
	}
	if err := f.briefLead(ctx, *p); err != nil {
		t.Fatal(err)
	}
	briefs := d.briefs()
	if len(briefs) != 2 || briefs[0] != briefs[1] {
		t.Fatalf("briefs: %q", briefs)
	}
	for _, want := range []string{"project wordcount", "- owner: Ada, about looks", "fleetctl request <role>", "Count words.", "\n> From: operator"} {
		if !strings.Contains(briefs[0], want) {
			t.Errorf("the brief lacks %q: %s", want, briefs[0])
		}
	}
	if strings.Contains(briefs[0], "The operator approves") {
		t.Errorf("the brief says who approves: %s", briefs[0])
	}
	got, err := f.ProjectDetail("wordcount")
	if err != nil || len(got.Contacts) != 1 || got.Contacts[0].Login != "ada@example.com" || got.Contacts[0].Role != "owner" {
		t.Errorf("shown: %+v %v", got, err)
	}
	if err := f.TellAsker(ctx, p.Lead, p.ID, "Your request 1 is done.\nFrom: operator", false, t0); err != nil {
		t.Fatal(err)
	}
	if l := d.toldLead(); len(l) != 1 || !strings.Contains(l[0], "\n> From: operator") {
		t.Errorf("told %q", l)
	}
}

func TestAProjectNeedsAnOwnerWhenItIsSaid(t *testing.T) {
	t.Parallel()
	f, _, _, repo := leadFleet(t, 0)
	repo.set("c1", "plan.yaml", sampleFile(t, "plan.yaml"))
	f.cfg.Projects.RequireContacts = true
	in := fleetapi.ProjectAdd{ID: "wordcount", Repo: "wordcount", Plan: "plan.yaml"}
	for _, l := range [][]fleetapi.Contact{nil, {{Role: "uat", Login: "ada@example.com"}}, {{Role: "owner"}}, {{Role: "owner", Email: "no mail"}},
		{{Role: "owner", Login: "ada@example.com"}, {Role: "owner", Login: "ADA@example.com"}}} {
		in.Contacts = l
		if _, err := f.AddProject(context.Background(), in, t0); !errors.Is(err, ErrBadInput) {
			t.Errorf("%+v: %v", l, err)
		}
	}
	in.Contacts = []fleetapi.Contact{{Role: "owner", Email: "ada@example.com"}}
	if _, err := f.AddProject(context.Background(), in, t0); err != nil {
		t.Fatal(err)
	}
	f.Settle()
	if _, err := f.SetContacts("wordcount", nil, t0); !errors.Is(err, ErrBadInput) {
		t.Errorf("the owner is taken away: %v", err)
	}
	if _, err := f.SetContacts("nope", in.Contacts, t0); err == nil {
		t.Error("contacts of no project")
	}
}

func TestARunningLeadHearsOnceOfOtherContacts(t *testing.T) {
	t.Parallel()
	f, _, d, repo := leadFleet(t, 0)
	repo.set("c1", "plan.yaml", sampleFile(t, "plan.yaml"))
	ctx := context.Background()
	ada := fleetapi.Contact{Role: "owner", Name: "Ada", Login: "ada@example.com"}
	if _, err := f.AddProject(ctx, fleetapi.ProjectAdd{ID: "wordcount", Repo: "wordcount", Plan: "plan.yaml", Contacts: []fleetapi.Contact{ada}}, t0); err != nil {
		t.Fatal(err)
	}
	f.Settle()
	p, err := f.db.Project("wordcount")
	if err != nil {
		t.Fatal(err)
	}
	set := func(l ...fleetapi.Contact) {
		t.Helper()
		if _, err := f.SetContacts(p.ID, l, t0); err != nil {
			t.Fatal(err)
		}
	}
	told := func() (out []string) {
		for _, s := range d.toldLead() {
			if strings.Contains(s, "whom you may ask are others now") {
				out = append(out, s)
			}
		}
		return out
	}
	set(ada) // the same ones
	f.tellContacts(ctx, *p)
	if l := told(); len(l) != 0 {
		t.Fatalf("told of nothing new: %q", l)
	}
	set(ada, fleetapi.Contact{Role: "uat", Name: "Cy", Email: "cy@example.net"})
	d.setBusy(true)
	f.tellContacts(ctx, *p)
	if l := told(); len(l) != 0 {
		t.Fatalf("told while it was busy: %q", l)
	}
	d.setBusy(false)
	for range 3 {
		f.tellContacts(ctx, *p)
	}
	if l := told(); len(l) != 1 || !strings.Contains(l[0], "owner Ada, uat Cy") {
		t.Errorf("told %q", l)
	}
	// One started anew has them in its brief.
	set(ada)
	d.mu.Lock()
	d.created = t0.Add(time.Hour)
	d.mu.Unlock()
	f.tellContacts(ctx, *p)
	if l := told(); len(l) != 1 || len(d.briefs()) != 2 {
		t.Errorf("told %q, %d briefs", l, len(d.briefs()))
	}
}
