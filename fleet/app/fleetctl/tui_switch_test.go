package fleetctl

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/hosts"
	"github.com/MelloB1989/karmax/fleet/internal/tailnet"
	"github.com/MelloB1989/karmax/fleet/internal/tui"
)

func setFollowEvery(t *testing.T, d time.Duration) {
	old := hosts.FollowEvery
	hosts.FollowEvery = d
	t.Cleanup(func() { hosts.FollowEvery = old })
}

func TestTheTUISwitchesThroughTailscale(t *testing.T) {
	_, b, ts := onA(t)
	_, calls := fakeTailscale(t, ts, abTable, "", map[string]string{"b2b2": netB}, 0)
	setFollowEvery(t, 20*time.Millisecond)
	c, err := newClient()
	if err != nil {
		t.Fatal(err)
	}
	f := hosts.NewFollower(&tailnet.Local{Socket: ts.sock}, c, "build-a")
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); f.Run(ctx) }()
	defer func() { cancel(); <-done }()
	tf := tuiFleets{f}
	rows := tf.List()
	if len(rows) != 2 || !rows[0].Current || rows[0].Tailnet != netA || rows[1].Host != "runner-b" {
		t.Fatalf("rows %+v", rows)
	}
	changed := tf.Changed()
	if err := tf.Switch(ctx, netB); err != nil {
		t.Fatal(err)
	}
	select {
	case <-changed:
	default:
		t.Fatal("the follower's generation did not end")
	}
	if f.Client().Base != b.srv.URL || b.count("/v1/whoami") == 0 || !slices.Contains(calls(), "switch b2b2") {
		t.Fatalf("on %s, whoami %d, calls %q", f.Client().Base, b.count("/v1/whoami"), calls())
	}
	if desk, _ := tf.State(); !strings.Contains(desk, filepath.Join("fleets", netB)) {
		t.Fatalf("state %q", desk)
	}
	if l, _ := hosts.LastFleet(); l.Tailnet != netB {
		t.Fatalf("last %q", l.Tailnet)
	}
}

func TestTheTUIOffersNoSwitchOnAFleetHost(t *testing.T) {
	_, _, ts := onA(t)
	c, err := newClient()
	if err != nil {
		t.Fatal(err)
	}
	tf := tuiFleets{hosts.NewFollower(&tailnet.Local{Socket: ts.sock}, c, "build-a")}
	if len(tf.List()) != 2 {
		t.Fatalf("rows %+v", tf.List())
	}
	t.Run("fleet.yaml", func(t *testing.T) {
		p := filepath.Join(t.TempDir(), "fleet.yaml")
		putFile(t, p, "", 0o600)
		t.Setenv("FLEET_CONFIG", p)
		if got := tf.List(); got != nil {
			t.Fatalf("rows %+v", got)
		}
	})
	t.Run("FLEETD_URL", func(t *testing.T) {
		t.Setenv("FLEETD_URL", "http://192.0.2.30:7878")
		if got := tf.List(); got != nil {
			t.Fatalf("rows %+v", got)
		}
	})
}

// stuckFleetd is a fleetd whose every request but whoami waits until it is cut off; began gets each path.
func stuckFleetd(t *testing.T) (url string, began chan string) {
	began = make(chan string, 16)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		began <- r.URL.Path
		<-r.Context().Done()
	}))
	t.Cleanup(func() { srv.CloseClientConnections(); srv.Close() })
	return srv.URL, began
}

// followingApp is a client on fleet A at urlA that follows ts to B.
func followingApp(t *testing.T, urlA string) (ac *hosts.API, b *tailnetFleetdFake, toB func()) {
	t.Helper()
	b = newTailnetFleetd(t, "office", "full")
	twoFleets(t, urlA, b.srv.URL)
	t.Setenv("FLEET_FILES_LAN", "off")
	ts := newSwitchingTailscaled(t, map[string][]fakePeer{netA: nil, netB: nil}, netA)
	c, err := newClient()
	if err != nil {
		t.Fatal(err)
	}
	old := hosts.SameMachine
	hosts.SameMachine = func(string) bool { return false }
	t.Cleanup(func() { hosts.SameMachine = old })
	ac = &hosts.API{C: c, F: hosts.NewFollower(&tailnet.Local{Socket: ts.sock}, c, "build-a")}
	return ac, b, func() { ts.switchTo(netB); ac.F.Poll(context.Background()) }
}

func (f *tailnetFleetdFake) all() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.paths)
}

// Every kind of call the TUI makes, for the fleet it starts on.
var fleetCalls = []struct {
	name string
	call func(ctx context.Context, a fleetapi.Client) error
}{
	{"a task", func(ctx context.Context, a fleetapi.Client) error { _, err := a.Task(ctx, "t-1"); return err }},
	{"a listing", func(ctx context.Context, a fleetapi.Client) error { _, err := a.FilesList(ctx, "~"); return err }},
	{"a read", func(ctx context.Context, a fleetapi.Client) error {
		_, err := a.FilesRead(ctx, "~/a", 0, -1, time.Time{})
		return err
	}},
	{"a chunk", func(ctx context.Context, a fleetapi.Client) error {
		_, err := a.FilesPut(ctx, "~", "a", "id-1", 0, 5, strings.NewReader("hello"))
		return err
	}},
	{"a directory up", func(ctx context.Context, a fleetapi.Client) error {
		_, err := a.FilesUntar(ctx, "~", strings.NewReader("hello"))
		return err
	}},
	{"a directory down", func(ctx context.Context, a fleetapi.Client) error { _, err := a.FilesTar(ctx, "~/d"); return err }},
	{"a paste", func(ctx context.Context, a fleetapi.Client) error {
		_, err := a.DeskPaste(ctx, "s-1", "a.txt", strings.NewReader("hello"), 5, false)
		return err
	}},
	{"a terminal", func(ctx context.Context, a fleetapi.Client) error {
		_, err := a.DeskTerm(ctx, "s-1", 80, 24, false)
		return err
	}},
}

func TestACallInFlightWhenTheFleetChangesIsDropped(t *testing.T) {
	for _, c := range fleetCalls {
		t.Run(c.name, func(t *testing.T) {
			urlA, began := stuckFleetd(t)
			ac, b, toB := followingApp(t, urlA)
			res := make(chan error, 1)
			go func() { res <- c.call(context.Background(), ac) }()
			select {
			case <-began:
			case err := <-res:
				t.Fatalf("it never reached A: %v", err)
			case <-time.After(10 * time.Second):
				t.Fatal("it never reached A")
			}
			toB()
			select {
			case err := <-res:
				if !errors.Is(err, tui.ErrFleetChanged) {
					t.Fatalf("err %v", err)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("the call outlived its fleet")
			}
			if got := b.all(); len(got) != 0 {
				t.Fatalf("B got %q", got)
			}
		})
	}
}

// The tabs' client is one fleet's: a transfer's next chunk, or a paste sent
// late, never goes to the fleet followed by then.
func TestWorkBegunOnOneFleetNeverReachesAnother(t *testing.T) {
	for _, c := range fleetCalls {
		t.Run(c.name, func(t *testing.T) {
			urlA, began := stuckFleetd(t)
			ac, b, toB := followingApp(t, urlA)
			onA := ac.OnFleet()
			toB()
			if err := c.call(context.Background(), onA); !errors.Is(err, tui.ErrFleetChanged) {
				t.Fatalf("err %v", err)
			}
			if got := b.all(); len(got) != 0 || len(began) != 0 {
				t.Fatalf("B got %q, A %d", got, len(began))
			}
			if _, err := ac.OnFleet().Task(context.Background(), "t-1"); err != nil || b.count("/v1/tasks/t-1") != 1 {
				t.Fatalf("the new fleet's client: %v %q", err, b.all())
			}
		})
	}
}

// A decision takes the operator's client first: it stays with its fleet too.
func TestALateDecisionReachesNoFleet(t *testing.T) {
	a := newAuthFleetd(t, "fleet-a")
	ac, b, toB := followingApp(t, a.srv.URL)
	noEnvToken(t)
	writeToken(t, netA, "op-token-a\n", 0o600)
	d, ok := ac.OnFleet().(interface {
		Decide(ctx context.Context, id int64, approve bool, reason string) error
	})
	if !ok {
		t.Fatal("the bound client decides nothing")
	}
	toB()
	if err := d.Decide(context.Background(), 7, true, ""); err == nil || a.requests() != 0 || len(b.all()) != 0 {
		t.Fatalf("err %v, A %d, B %q", err, a.requests(), b.all())
	}
}

// Fleet A's local network, once found, takes none of B's bytes.
func TestTheLANRouteIsOneFleets(t *testing.T) {
	old := hosts.SameMachine
	hosts.SameMachine = func(string) bool { return false }
	t.Cleanup(func() { hosts.SameMachine = old; hosts.LANState = hosts.LANRoute{} })
	hosts.LANState = hosts.LANRoute{Of: netA, Base: "https://192.0.2.10:7879", Token: "lan-a", Expires: time.Now().Add(time.Hour), HC: http.DefaultClient, Looked: time.Now()}
	b := newTailnetFleetd(t, "office", "full")
	onA, onB := &hosts.API{C: &hosts.Conn{Base: "http://192.0.2.10:7878", Tailnet: netA}}, &hosts.API{C: &hosts.Conn{Base: b.srv.URL, Tailnet: netB}}
	if got := onA.Bulk(context.Background()); got.Token != "lan-a" {
		t.Fatalf("A's own LAN: %+v", got)
	}
	if got := onB.FilesRoute(); got != fleetapi.RouteTailnet {
		t.Fatalf("B's route %s", got)
	}
	if got := onB.Bulk(context.Background()); got.Base != b.srv.URL || got.Token != "" {
		t.Fatalf("B's bytes go to %+v", got)
	}
}
