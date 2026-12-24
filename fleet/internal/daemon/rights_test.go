package daemon

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
	"github.com/MelloB1989/karmax/fleet/internal/tailnet"
)

// closed says whether ch was closed.
func closed(ch <-chan struct{}) bool {
	select {
	case <-ch:
		return true
	default:
		return false
	}
}

// Every change of a device's access is told once it can be read, and nothing else is.
func TestAChangeOfAccessIsTold(t *testing.T) {
	t.Parallel()
	f, _, _ := newFleet(t)
	sandboxed(f)
	w := tailnet.Who{Node: "friend-laptop", Login: "friend@example.com", StableID: "n1"}
	if err := f.Knocked(w, t0); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		op     string
		agents []string
		role   fleetapi.Role
	}{
		{fleetapi.AccessLend, []string{"agent-05"}, fleetapi.RoleGuest},
		{fleetapi.AccessUnlend, []string{"agent-05"}, fleetapi.RoleGuest},
		{fleetapi.AccessAdmin, nil, fleetapi.RoleAdmin},
		{fleetapi.AccessRevoke, nil, ""},
	} {
		ch := f.RightsChanged()
		f.Tick(context.Background(), t0)
		assignAs(t, f, "agent-03", "T-"+c.op, "operator")
		if closed(ch) {
			t.Errorf("before %s: told of nothing", c.op)
		}
		if _, err := f.ChangeAccess(fleetapi.AccessChange{Op: c.op, Device: "friend-laptop", Agents: c.agents}, "operator", t0); err != nil {
			t.Fatalf("%s: %v", c.op, err)
		}
		if !closed(ch) {
			t.Errorf("%s was not told", c.op)
		}
		if d, err := f.ResolveDevice(w, t0); err != nil || d.Role != c.role {
			t.Errorf("%s: %+v %v", c.op, d, err)
		}
	}
}

// A project's close is told once its lead's token is no good, and so is the token's own end.
func TestTheEndOfALeadsTokenIsTold(t *testing.T) {
	t.Parallel()
	f, _, _ := doneShop(t)
	p, err := f.db.Project("shop")
	if err != nil {
		t.Fatal(err)
	}
	ch := f.RightsChanged()
	if err := f.revokeLeadToken("shop"); err != nil || !closed(ch) {
		t.Errorf("the token's end: told %v, %v", closed(ch), err)
	}
	// The close is told though the token's file cannot be removed.
	if err := os.MkdirAll(filepath.Join(f.leadsDir(), "shop.token", "x"), 0o700); err != nil {
		t.Fatal(err)
	}
	ch = f.RightsChanged()
	if err := f.closeNow(context.Background(), *p, t1); err != nil || !closed(ch) {
		t.Errorf("the close: told %v, %v", closed(ch), err)
	}
	if cur, err := f.db.Project("shop"); err != nil || cur.State != ledger.ProjectClosed {
		t.Errorf("%+v %v", cur, err)
	}
}
