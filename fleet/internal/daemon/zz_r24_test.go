package daemon

import (
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/config"
	"github.com/MelloB1989/karmax/fleet/internal/quotaprobe"
)

func TestR24NoOrgRefusedLoop(t *testing.T) {
	r := newTokenFleet(t, config.ClaudeTokens{Required: true})
	r.a.r.Org = ""
	r.put(t, "asha@example.com", false, t0)
	r.cfg.ClaudeTokens.Orgs = []string{"org-company"}
	r.a.says(quotaprobe.ErrDenied)
	n := r.a.count()
	for i := 1; i <= 120; i++ {
		r.check(t0.Add(time.Duration(i) * 30 * time.Second))
	}
	t.Logf("no-org refused: asked %d times in one hour of 30 s ticks", r.a.count()-n)
}

func TestR24RefusedRateAndDelete(t *testing.T) {
	r := newTokenFleet(t, config.ClaudeTokens{Required: true})
	r.put(t, "asha@example.com", false, t0)
	r.a.says(quotaprobe.ErrDenied)
	n := r.a.count()
	at := t0.Add(6 * time.Hour)
	for i := 0; i < 2*24*120; i++ {
		at = at.Add(30 * time.Second)
		r.check(at)
		if i == 24*120+30 {
			t.Logf("first day: %d", r.a.count()-n)
			n = r.a.count()
		}
	}
	t.Logf("second day: %d", r.a.count()-n)
	if err := r.RemoveClaudeToken(t.Context(), "asha@example.com", "admin"); err != nil {
		t.Fatal(err)
	}
	n = r.a.count()
	for i := 0; i < 2000; i++ {
		at = at.Add(30 * time.Second)
		r.check(at)
	}
	t.Logf("after delete: %d", r.a.count()-n)
}
