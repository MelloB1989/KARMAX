package fleetctl

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/hosts"
)

func TestProjectCloseStartsTheGraceOrClosesNow(t *testing.T) {
	at := time.Now().Add(30 * time.Minute).Truncate(time.Minute)
	f := &fakeFleetd{reply: map[string]string{"/v1/projects/shop/close": mustJSON(t, fleetapi.ProjectSummary{ID: "shop", State: "active", CloseAt: at})}}
	out, err := fleetctl(t, f, "project", "close", "shop")
	if err != nil || out != "shop closes at "+clock(at)+" unless more work is added; --now closes it at once\n" {
		t.Fatalf("%q %v", out, err)
	}
	if f.reqs[0] != `POST /v1/projects/shop/close {}` {
		t.Fatal(f.reqs[0])
	}
	f.reply["/v1/projects/shop/close"] = mustJSON(t, fleetapi.ProjectSummary{ID: "shop", State: "closed", ClosedAt: at})
	out, err = fleetctl(t, f, "project", "close", "shop", "--now")
	if err != nil || out != "closed shop: its lead's conversation is kept; fleetctl project reopen shop brings it back\n" {
		t.Fatalf("%q %v", out, err)
	}
	if f.reqs[1] != `POST /v1/projects/shop/close {"now":true}` {
		t.Fatal(f.reqs[1])
	}
	if _, err := fleetctl(t, f, "project", "close"); err == nil || !strings.Contains(err.Error(), "project close <id> [--now]") {
		t.Fatal(err)
	}
}

func TestProjectReopenSaysHowItsLeadCameBack(t *testing.T) {
	f := &fakeFleetd{reply: map[string]string{"/v1/projects/shop/reopen": mustJSON(t, fleetapi.ProjectSummary{ID: "shop", State: "active", Lead: "lead-shop", Note: "conversation resumed"})}}
	out, err := fleetctl(t, f, "project", "reopen", "shop")
	if err != nil || out != "reopened shop: lead lead-shop, conversation resumed\n" || !strings.HasPrefix(f.reqs[0], "POST /v1/projects/shop/reopen") {
		t.Fatalf("%q %v %v", out, err, f.reqs)
	}
}

func TestProjectLsShowsWhenProjectsClose(t *testing.T) {
	c, w := time.Now().Add(-time.Hour).Truncate(time.Minute), time.Now().Add(20*time.Minute).Truncate(time.Minute)
	f := &fakeFleetd{reply: map[string]string{"/v1/projects": mustJSON(t, []fleetapi.ProjectSummary{
		{ID: "shop", State: "closed", ClosedAt: c},
		{ID: "web", State: "active", CloseAt: w},
		{ID: "docs", State: "active"},
	})}}
	out, err := fleetctl(t, f, "project", "ls")
	if err != nil || !strings.Contains(out, "closed "+clock(c)) || !strings.Contains(out, "active, closes "+clock(w)) {
		t.Fatalf("%q %v", out, err)
	}
	for _, l := range strings.Split(out, "\n") {
		if strings.HasPrefix(l, "docs ") {
			if fs := strings.Fields(l); len(fs) < 2 || fs[1] != "active" || strings.Contains(l, "closes") {
				t.Fatalf("docs: %q", l)
			}
		}
	}
}

func TestTheTUIClientReadsTheArchive(t *testing.T) {
	t.Setenv(hosts.OperatorTokenEnv, "")
	f := &fakeFleetd{reply: map[string]string{
		"/v1/projects/shop/conversation": mustJSON(t, fleetapi.LeadConversation{Project: "shop", Lead: "lead-shop", Turns: []fleetapi.ConversationTurn{{Role: "assistant", Text: "Done here."}}}),
		"/v1/projects/shop/reopen":       mustJSON(t, fleetapi.ProjectSummary{ID: "shop", State: "active", Note: "conversation resumed"}),
	}}
	srv := httptest.NewServer(f)
	defer srv.Close()
	a := &hosts.API{C: &hosts.Conn{Base: srv.URL, Token: "tok"}}
	var _ fleetapi.LeadArchiveClient = a
	c, err := a.LeadConversation(context.Background(), "shop")
	if err != nil || c.Lead != "lead-shop" || len(c.Turns) != 1 || c.Turns[0].Text != "Done here." {
		t.Fatalf("%+v %v", c, err)
	}
	s, err := a.ReopenProject(context.Background(), "shop")
	if err != nil || s.State != "active" || s.Note != "conversation resumed" {
		t.Fatalf("%+v %v", s, err)
	}
	if len(f.reqs) != 2 || !strings.HasPrefix(f.reqs[0], "GET /v1/projects/shop/conversation") || !strings.HasPrefix(f.reqs[1], "POST /v1/projects/shop/reopen") {
		t.Fatal(f.reqs)
	}
}

func TestCloseWithAnOutcomeAndRestartALead(t *testing.T) {
	f := &fakeFleetd{reply: map[string]string{
		"/v1/projects/shop/close": mustJSON(t, fleetapi.ProjectSummary{ID: "shop", State: "closed", Outcome: "shipped", Note: "there was no conversation of its lead to keep: x"}),
		"/v1/projects/shop/lead":  mustJSON(t, fleetapi.ProjectSummary{ID: "shop", State: "active", Lead: "lead-shop", Note: "conversation resumed"}),
	}}
	if out, err := fleetctl(t, f, "project", "close", "shop", "--outcome", "shipped", "--merged", "cart, checkout", "--reason", "live"); err != nil || out != "closed shop: there was no conversation of its lead to keep: x\n" {
		t.Fatalf("%q %v", out, err)
	}
	if out, err := fleetctl(t, f, "project", "lead", "shop", "--restart"); err != nil || !strings.Contains(out, "lead-shop, conversation resumed") {
		t.Fatalf("%q %v", out, err)
	}
	if _, err := fleetctl(t, f, "project", "lead", "shop"); err == nil {
		t.Fatal("a restart nobody asked for")
	}
	if len(f.reqs) != 2 || !strings.Contains(f.reqs[0], `"outcome":"shipped","merged":["cart","checkout"],"reason":"live"`) || !strings.HasPrefix(f.reqs[1], "POST /v1/projects/shop/lead") {
		t.Fatal(f.reqs)
	}
}
