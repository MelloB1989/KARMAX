package fleetctl

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/hosts"
	"github.com/MelloB1989/karmax/fleet/internal/tailnet"
)

// heldApp is the TUI's client on fleet A, which asks before it moves.
func heldApp(t *testing.T) (ac *hosts.API, a, b *tailnetFleetdFake, ts *switchingTailscaled) {
	t.Helper()
	a, b, ts = onA(t)
	c, err := newClient()
	if err != nil {
		t.Fatal(err)
	}
	ac = &hosts.API{C: c, F: hosts.NewFollower(&tailnet.Local{Socket: ts.sock}, c, "build-a")}
	ac.F.AskFirst = true
	return ac, a, b, ts
}

func TestAHeldFleetIsSentNothingAndGoesOn(t *testing.T) {
	ac, a, b, ts := heldApp(t)
	ctx := context.Background()
	bound, changed := ac.OnFleet(), tuiFleets{ac.F}.Changed()
	_, turned := ac.F.Held()
	ts.switchTo(netB)
	ac.F.Poll(ctx)
	select {
	case <-turned:
	default:
		t.Fatal("nobody is told")
	}
	na, nb := len(a.all()), len(b.all())
	conn := *ac.F.Client()
	if err := conn.Do("GET", "/v1/whoami", nil, nil); err == nil || !strings.Contains(err.Error(), "is gone: this machine is on tailnet "+netB) {
		t.Errorf("a connection: %v", err)
	}
	for name, err := range map[string]error{
		"bound":  func() error { return bound.Decide(ctx, 5, true, "") }(),
		"follow": ac.Decide(ctx, 5, true, ""),
	} {
		if err == nil || !strings.Contains(err.Error(), netB) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if err := (tuiFleets{ac.F}).attach("agent-01", fleetapi.TermType).Run(); err == nil || !strings.Contains(err.Error(), netB) {
		t.Errorf("attach: %v", err)
	}
	if len(a.all()) != na || len(b.all()) != nb {
		t.Fatalf("sent: A %q, B %q", a.all()[na:], b.all()[nb:])
	}
	if h := ac.F.Header(); !strings.Contains(h, "gone: now on "+netB) {
		t.Errorf("header %q", h)
	}
	ts.switchTo(netA)
	ac.F.Poll(ctx)
	if on, _ := ac.F.Held(); on != "" {
		t.Fatalf("held for %q on its own tailnet", on)
	}
	select {
	case <-changed:
		t.Fatal("the fleet counts as changed")
	default:
	}
	_ = ac.Decide(ctx, 5, true, "")
	if len(a.all()) == na || len(b.all()) != nb {
		t.Fatal("it does not go on with A")
	}
}

func TestAHeldFleetIsLeftOnlyForTheTailnetNamed(t *testing.T) {
	ac, _, _, ts := heldApp(t)
	ctx := context.Background()
	ts.switchTo(netB)
	ac.F.Poll(ctx)
	ac.F.Follow(ctx, netC, false)
	if on := ac.F.Client().Tailnet; on != netA {
		t.Fatalf("went to %s", on)
	}
	ts.switchTo(netC) // between the decision and the move
	ac.F.Follow(ctx, netB, false)
	if on, _ := ac.F.Held(); ac.F.Client().Tailnet != netA || on != netC {
		t.Fatalf("on %s, held for %q", ac.F.Client().Tailnet, on)
	}
	ts.switchTo(netB)
	ac.F.Poll(ctx)
	ac.F.Follow(ctx, netB, false)
	if on, _ := ac.F.Held(); ac.F.Client().Tailnet != netB || on != "" || !ac.F.Alone() {
		t.Fatalf("on %s, held for %q, alone %v", ac.F.Client().Tailnet, on, ac.F.Alone())
	}
}

func TestFGoesOnWhereTailscaleAlreadyIs(t *testing.T) {
	ac, _, _, ts := heldApp(t)
	ctx := context.Background()
	tf := tuiFleets{ac.F}
	ts.switchTo(netB)
	ac.F.Poll(ctx)
	if err := tf.Switch(ctx, netB); err != nil {
		t.Fatal(err)
	}
	if ac.F.Client().Tailnet != netB || tf.Alone() {
		t.Fatalf("on %s, alone %v", ac.F.Client().Tailnet, tf.Alone())
	}
	ts.switchTo(netC) // not a saved fleet's
	ac.F.Poll(ctx)
	if rows := tf.List(); len(rows) != 3 || rows[0].Tailnet != netC {
		t.Fatalf("rows %+v", rows)
	}
}

// F back to the first tailnet moves Tailscale, and is a person's own move.
func TestFTakesTailscaleBack(t *testing.T) {
	ac, _, _, ts := heldApp(t)
	fakeTailscale(t, ts, abTable, "", map[string]string{"a1a1": netA, "b2b2": netB}, 0)
	setFollowEvery(t, 20*time.Millisecond)
	setSwitchWait(t, 10*time.Second, 20*time.Millisecond)
	ts.switchTo(netB)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); ac.F.Run(ctx) }()
	defer func() { cancel(); <-done }()
	for end := time.Now().Add(5 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		if on, _ := ac.F.Held(); on == netB {
			break
		} else if time.Now().After(end) {
			t.Fatal("never held")
		}
	}
	tf := tuiFleets{ac.F}
	if err := tf.Switch(ctx, netA); err != nil {
		t.Fatal(err)
	}
	if on, _ := ac.F.Held(); ac.F.Client().Tailnet != netA || on != "" || tf.Alone() {
		t.Fatalf("on %s, held for %q, alone %v", ac.F.Client().Tailnet, on, tf.Alone())
	}
	if desk, _ := tf.State(); !strings.Contains(desk, filepath.Join("fleets", netA)) {
		t.Fatalf("state %q", desk)
	}
}

// A switch that fails leaves the held host on the screen.
func TestAFailedSwitchKeepsTheHeldFleet(t *testing.T) {
	ac, a, _, ts := heldApp(t)
	fakeTailscale(t, ts, abTable, "", nil, 1)
	setSwitchWait(t, 200*time.Millisecond, 20*time.Millisecond)
	ctx := context.Background()
	ts.switchTo(netB)
	ac.F.Poll(ctx)
	n, changed := len(a.all()), tuiFleets{ac.F}.Changed()
	if err := (tuiFleets{ac.F}).Switch(ctx, netA); err == nil {
		t.Fatal("no error")
	}
	ac.F.Poll(ctx)
	select {
	case <-changed:
		t.Fatal("the fleet counts as changed")
	default:
	}
	if on, _ := ac.F.Held(); ac.F.Client().Tailnet != netA || on != netB || len(a.all()) != n {
		t.Fatalf("on %s, held for %q", ac.F.Client().Tailnet, on)
	}
}
