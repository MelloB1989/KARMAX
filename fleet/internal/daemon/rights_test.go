package daemon

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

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

// A change that failed is told too: it may have been written before it failed.
func TestAFailedChangeOfAccessIsTold(t *testing.T) {
	t.Parallel()
	f, _, _ := newFleet(t)
	ch := f.RightsChanged()
	if _, err := f.ChangeAccess(fleetapi.AccessChange{Op: fleetapi.AccessRevoke, Device: "nobody"}, "operator", t0); err == nil || !closed(ch) {
		t.Errorf("told %v, error %v", closed(ch), err)
	}
}

// A queued run asks again, as it is placed, who may run it and on what.
func TestAQueuedRunIsPlacedByTheRightsOfThatMoment(t *testing.T) {
	t.Parallel()
	gone := errors.New("not yours any more")
	for _, c := range []struct {
		name  string
		then  []string
		err   error
		agent string
	}{
		{"lent others", []string{"agent-02"}, nil, "agent-02"},
		{"unlent", nil, gone, ""},
		{"unreadable for a moment", []string{"agent-01"}, ErrConflict, "agent-01"},
	} {
		f, _ := newPool(t)
		if err := f.Assign(context.Background(), "agent-01", "T-op", "operator", "", t0); err != nil {
			t.Fatal(err)
		}
		asked := 0
		still := func() ([]string, error) {
			switch asked++; {
			case asked < 3:
				return []string{"agent-01"}, nil // at work
			case asked == 3:
				if err := f.Close("", "T-op", "done", "", "", t0); err != nil {
					t.Error(err)
				}
				return c.then, c.err
			}
			return c.then, nil
		}
		rep, err := f.Run(context.Background(), RunRequest{Brief: "x", From: "friend@example.com", Task: "T-friend",
			Among: []string{"agent-01"}, Still: still, Queue: 5 * time.Second}, t0)
		if rep.Agent != c.agent || (err == nil) != (c.agent != "") || c.agent == "" && !errors.Is(err, c.err) {
			t.Errorf("%s: placed on %q, %v", c.name, rep.Agent, err)
		}
		if _, err := f.db.Task("T-friend"); (err == nil) != (c.agent != "") {
			t.Errorf("%s: the task: %v", c.name, err)
		}
	}
}
