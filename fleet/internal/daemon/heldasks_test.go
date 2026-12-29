package daemon

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/config"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
	"github.com/MelloB1989/karmax/fleet/internal/outbound"
)

// brokenAsks takes no ask.
type brokenAsks struct{}

func (brokenAsks) Create(context.Context, outbound.KarmaxAsk) (outbound.KarmaxAskState, error) {
	return outbound.KarmaxAskState{}, errors.New("away")
}
func (brokenAsks) Decide(context.Context, string, string, string) error { return nil }

func TestAProjectApprovalComesToTheChatByTheRulesOfRequests(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		clock     config.Requests
		login     string
		operators int
		decided   int // minutes until it is decided here, 0 for never
		away      bool
		at        int // the minute it is asked in the chat, -1 for never
		notices   int
	}{
		"nobody decides":                {operators: 2, at: 60},
		"decided in time":               {operators: 2, decided: 30, at: -1},
		"one operator":                  {operators: 1, at: 0},
		"now":                           {clock: config.Requests{ChatGroup: "now"}, operators: 2, at: 0},
		"never":                         {clock: config.Requests{ChatGroup: "never"}, operators: 2, at: -1},
		"never, but nobody has the app": {clock: config.Requests{ChatGroup: "never"}, operators: 0, at: 0},
		"named":                         {clock: config.Requests{ChatTo: []string{"op0@example.com"}}, login: "Op0@example.com", operators: 2, at: 60},
		"somebody else is named":        {clock: config.Requests{ChatTo: []string{"ada@example.com"}}, login: "op0@example.com", operators: 2, at: -1, notices: 1},
		"nobody said whose chats":       {clock: config.Requests{ChatTo: []string{"ada@example.com"}}, operators: 2, at: -1, notices: 1},
		"the chat is away: a notice":    {operators: 2, away: true, at: -1, notices: 1},
		"after two hours by the config": {clock: config.Requests{NextAfter: 2 * time.Hour}, operators: 2, at: 120},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newMergeRig(t, mergePlan)
			k := &fakeAsks{}
			srv := httptest.NewServer(http.HandlerFunc(k.serve))
			defer srv.Close()
			c.clock.QuietFrom, c.clock.QuietTo = "00:00", "00:00"
			r.f.cfg.Requests = c.clock
			r.f.cfg.Karmax.Asks = &config.KarmaxAsks{URL: srv.URL, CallbackURL: "http://192.0.2.10:7070", Login: c.login}
			r.f.SetAsks(outbound.KarmaxAsks{URL: srv.URL, Token: "karmax-token"})
			if c.away {
				r.f.SetAsks(brokenAsks{})
			}
			start := r.tick()
			for i := range c.operators {
				for _, device := range []string{"a", "b"} { // two devices are one operator
					n := "op" + itoa(i)
					noErr(t, r.f.db.Tag(fleetapi.Device{Role: fleetapi.RoleAdmin, StableID: n + device, Name: n + device, Login: n + "@example.com", TaggedAt: start, TaggedBy: "operator"}))
				}
			}
			was := len(r.alerts())
			a, err := r.f.fileProjectApproval(t.Context(), ledger.Approval{Agent: "lead-shop", Tool: "merge", Kind: ledger.ApprovalMerge, Project: "shop", Ref: "99"}, "Merge it", "why", start)
			noErr(t, err)
			at := -1
			for minute := range 200 {
				now := start.Add(time.Duration(minute) * time.Minute)
				if c.decided > 0 && minute == c.decided {
					_, err := r.f.Decide(a.ID, "operator", true, false, "no", now)
					noErr(t, err)
				}
				r.f.sendHeldAsks(t.Context(), now)
				if at < 0 && len(k.created) > 0 {
					at = minute
				}
			}
			if at != c.at || len(k.created) > 1 {
				t.Errorf("asked in minute %d, %d times; want %d", at, len(k.created), c.at)
			}
			if n := len(r.alerts()) - was; n != c.notices {
				t.Errorf("%d notices, want %d: %q", n, c.notices, r.alerts())
			}
			if at >= 0 {
				if k.created[0]["title"] != "Merge it" || k.created[0]["body"] != "why" {
					t.Errorf("%+v", k.created[0])
				}
				_, err := r.f.Decide(a.ID, "operator", true, false, "no", start.Add(201*time.Minute))
				noErr(t, err)
				if len(k.decided) != 1 {
					t.Errorf("the chat was not told: %q", k.decided)
				}
			}
		})
	}
}

func askRig(t *testing.T) (*mergeRig, *fakeAsks, time.Time) {
	t.Helper()
	r, k := newMergeRig(t, mergePlan), &fakeAsks{}
	srv := httptest.NewServer(http.HandlerFunc(k.serve))
	t.Cleanup(srv.Close)
	r.f.cfg.Requests = config.Requests{QuietFrom: "00:00", QuietTo: "00:00"}
	r.f.cfg.Karmax.Asks = &config.KarmaxAsks{URL: srv.URL, CallbackURL: "http://192.0.2.10:7070"}
	r.f.SetAsks(outbound.KarmaxAsks{URL: srv.URL, Token: "karmax-token"})
	start := r.tick()
	for _, n := range []string{"op0", "op1"} {
		noErr(t, r.f.db.Tag(fleetapi.Device{Role: fleetapi.RoleAdmin, StableID: n, Name: n, Login: n + "@example.com", TaggedAt: start, TaggedBy: "operator"}))
	}
	return r, k, start
}

func TestAnApprovalThatWouldExpireBeforeItsTurnIsAskedNow(t *testing.T) {
	t.Parallel()
	for ttl, want := range map[time.Duration]int{30 * time.Minute: 1, time.Hour: 1, 2 * time.Hour: 0} {
		r, k, start := askRig(t)
		r.f.cfg.Merge.ApprovalTTL = ttl
		_, err := r.f.fileProjectApproval(t.Context(), ledger.Approval{Agent: "lead-shop", Tool: "merge", Kind: ledger.ApprovalMerge, Project: "shop", Ref: "99"}, "Merge it", "why", start)
		noErr(t, err)
		if len(k.created) != want {
			t.Errorf("one that lasts %s: asked %d times at once, want %d", ttl, len(k.created), want)
		}
	}
}

// fleetd stopped after the ask went out and before it was taken from what is held.
func TestAnApprovalThatIsInTheChatIsNotAskedAgain(t *testing.T) {
	t.Parallel()
	r, k, start := askRig(t)
	a, err := r.f.fileProjectApproval(t.Context(), ledger.Approval{Agent: "lead-shop", Tool: "merge", Kind: ledger.ApprovalMerge, Project: "shop", Ref: "99"}, "Merge it", "why", start)
	noErr(t, err)
	r.f.sendHeldAsks(t.Context(), start.Add(time.Hour))
	noErr(t, r.f.db.HoldAsk(ledger.HeldAsk{Approval: a.ID, Title: "Merge it", Body: "why", Due: start.Add(time.Hour)}))
	r.f.sendHeldAsks(t.Context(), start.Add(61*time.Minute))
	left, err := r.f.db.DueAsks(start.Add(2 * time.Hour))
	noErr(t, err)
	if len(k.created) != 1 || len(left) != 0 {
		t.Errorf("asked %d times, %d still held", len(k.created), len(left))
	}
}

func noErr(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func TestOnlyTheNamedOperatorsCount(t *testing.T) {
	t.Parallel()
	r, _, _ := askRig(t)
	if n := r.f.operators(); n != 2 {
		t.Fatalf("%d operators without a list", n)
	}
	r.f.cfg.Requests.Operators = []string{"OP1@example.com", "gone@example.com"}
	if n := r.f.operators(); n != 1 {
		t.Errorf("%d operators, want the named one", n)
	}
}
