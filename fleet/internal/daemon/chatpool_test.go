package daemon

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/agentchat"
	"github.com/MelloB1989/karmax/fleet/internal/custom"
	"github.com/MelloB1989/karmax/fleet/internal/reconcile"
)

func TestAChatsPoolIsRankedAsAPick(t *testing.T) {
	t.Parallel()
	f, _ := newPool(t)
	p := custom.Profile{Agents: []string{"*"}, Trusted: true}
	set(f, "agent-01", func(s *reconcile.State) { s.Quota.FiveHour, s.Quota.SevenDay = 40, 10 })
	set(f, "agent-02", func(s *reconcile.State) { s.Quota.FiveHour, s.Quota.SevenDay = 5, 10; s.Phase = reconcile.Working })
	set(f, "agent-03", func(s *reconcile.State) { s.Quota.FiveHour, s.Quota.SevenDay = 10, 10 })
	if got := f.chatPool(p, true); !slices.Equal(got, []string{"agent-03", "agent-01", "agent-02"}) {
		t.Errorf("ranked %q: want the lowest quota use first, a busy one last", got)
	}
	if got := f.chatPool(p, false); !slices.Equal(got, []string{"agent-01", "agent-02", "agent-03"}) {
		t.Errorf("not ranked %q", got)
	}
	if p.Trusted = false; len(f.chatPool(p, true)) != 0 {
		t.Error("a pattern took agents that are no sandboxes")
	}
	p.Trusted, p.Model = true, "opus"
	a := f.cfg.Agents["agent-03"]
	a.Models = []string{"haiku"}
	f.cfg.Agents["agent-03"] = a
	if got := f.chatPool(p, false); slices.Contains(got, "agent-03") {
		t.Errorf("%q: one of them may not run the model", got)
	}
}

func TestASecretLentToAChatIsWrittenDown(t *testing.T) {
	t.Parallel()
	f, _ := newPool(t)
	const value = "lent-made-up-0123456789"
	if _, err := f.SecretPut("gh-read", []byte(value), false, t0); err != nil {
		t.Fatal(err)
	}
	c := agentchat.Chat{ID: "agent-0123", Profile: "helpdesk"}
	if b, err := f.chatLend(c, "gh-read"); err != nil || string(b) != value {
		t.Fatalf("lent %q %v", b, err)
	}
	rs, err := f.SecretAudit("gh-read", time.Time{})
	if err != nil || len(rs) != 1 || rs[0].Via != "chat" || rs[0].Task != c.ID || rs[0].Agent != "chat:helpdesk" {
		t.Errorf("released %+v %v", rs, err)
	}
	if strings.Contains(fmt.Sprintf("%+v", rs), value) {
		t.Error("the value is in the log")
	}
	if _, err := f.chatLend(c, "none"); err == nil {
		t.Error("lent a secret that is not there")
	}
}

func TestAMirrorBesideAChatIsSaid(t *testing.T) {
	t.Parallel()
	f, _ := newPool(t)
	conf := custom.Config{Profiles: map[string]custom.Profile{"helpdesk": {Agents: []string{"*"}, Trusted: true}}}
	if out := OpenToChats(f.cfg, conf); len(out) != 0 {
		t.Errorf("code in the home: %q", out)
	}
	c := *f.cfg
	c.Code = "/srv/code"
	if out := OpenToChats(&c, conf); len(out) != 3 || !strings.Contains(out[0], "/srv/code") {
		t.Errorf("code beside it: %q", out)
	}
}
