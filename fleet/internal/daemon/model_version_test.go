package daemon

import (
	"context"
	"encoding/json"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/reconcile"
)

func TestAnAliasIsTheVersionItResolvesTo(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		want, id, display string
		is                bool
	}{
		{"opus", "claude-opus-5-6", "Opus 5.6", true},
		{"opus", "claude-opus-5-6[1m]", "Opus 5.6 (1M context)", true},
		{"opus", "claude-opus-5-5", "Opus 5.5", false},
		{"opus", "claude-opus-5", "Opus 5", false},
		{"opus", "", "Opus 5.6", true},
		{"opus", "", "Opus 5.5", false},
		{"sonnet", "claude-sonnet-5-6", "Sonnet 5.6", true},
		{"sonnet", "claude-sonnet-5-5", "Sonnet 5.5", false},
		{"haiku", "claude-haiku-5-5", "Haiku 5.5", true}, // the fleet pins no haiku
		{"claude-opus-5-5", "claude-opus-5-5-20260901", "Opus 5.5", true},
		{"claude-opus-5-5-20260901", "claude-opus-5-5", "Opus 5.5", true},
		{"claude-opus-5-5", "claude-opus-5-6", "Opus 5.6", false},
		{"opus", "", "", false},
		{"fable", "claude-fable-5-2", "Fable 5.2", true},
		{"claude-fable-5-2", "claude-fable-5-2", "Fable 5.2", true},
		{"claude-fable-5-2", "claude-fable-5", "Fable 5", false},
	} {
		if got := modelIs(c.want, c.id, c.display); got != c.is {
			t.Errorf("modelIs(%q, %q, %q) = %v", c.want, c.id, c.display, got)
		}
	}
}

// fleetd compares with the versions the image pins the aliases to.
func TestTheAliasVersionsAreTheOnesTheImagePins(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile("../../../packaging/fleet/home/settings.json")
	if err != nil {
		t.Fatal(err)
	}
	var s struct {
		Env map[string]string `json:"env"`
	}
	if err := json.Unmarshal(raw, &s); err != nil {
		t.Fatal(err)
	}
	for _, fam := range modelFamilies {
		if got, want := modelPins[fam], s.Env["ANTHROPIC_DEFAULT_"+strings.ToUpper(fam)+"_MODEL"]; got != want {
			t.Errorf("modelPins[%q] = %q, the image pins %q", fam, got, want)
		}
	}
}

func TestTheScreenShowsASwitchOnlyWithTheRightVersion(t *testing.T) {
	t.Parallel()
	const status = "\n──────\n❯ \n──────\n  agent-03 · Opus 5.5 · ctx 3%\n"
	for _, c := range []struct {
		screen, want string
		shows        bool
	}{
		{"❯ /model opus" + status, "opus", false},
		{"❯ /model opus\n  ⎿  Set model to Opus 5.6" + status, "opus", true},
		{"the lead wants Opus 5.6\n❯ /model opus" + status, "opus", false}, // said before the switch
		{"❯ /model claude-opus-5-5" + status, "claude-opus-5-5", true},
		{"❯ /model haiku\n  ⎿  Set model to Haiku 5.5" + status, "haiku", true},
	} {
		if got := showsModel(c.screen, c.want); got != c.shows {
			t.Errorf("showsModel(%q, %q) = %v", c.screen, c.want, got)
		}
	}
}

func TestWithNothingSetAnAgentRunsTheBuiltInDefault(t *testing.T) {
	t.Parallel()
	f, boxes, _ := newFleet(t)
	b := boxes["agent-03"]
	live(b, "agent-03", "claude-opus-5-5", "Opus 5.5")
	f.Tick(context.Background(), t0)
	if got := modelPrompts(b); !slices.Equal(got, []string{"/model opus"}) {
		t.Fatalf("prompts = %q, want /model opus", got)
	}
	if r, _ := f.Model("agent-03"); r.Wanted != "opus" {
		t.Fatalf("%+v", r)
	}
}

// A session that took the model and later runs another (someone typed /model) is asked again; so is one that never took it.
func TestAnIdleSessionOnAnotherModelIsAskedAgain(t *testing.T) {
	t.Parallel()
	f, boxes, _ := newFleet(t)
	ctx := context.Background()
	b := boxes["agent-03"]
	live(b, "agent-03", "claude-sonnet-5-6", "Sonnet 5.6")
	f.Tick(ctx, t0)
	live(b, "agent-03", "claude-opus-5-6", "Opus 5.6")
	f.Tick(ctx, t0.Add(time.Minute))
	live(b, "agent-03", "claude-opus-5-5", "Opus 5.5")
	f.Tick(ctx, t0.Add(2*time.Minute))
	if got := modelPrompts(b); len(got) != 2 {
		t.Fatalf("after a drift: %q, want a second /model opus", got)
	}
	f.Tick(ctx, t0.Add(3*time.Minute))
	if got := modelPrompts(b); len(got) != 2 {
		t.Fatalf("asked again at once: %q", got)
	}
	f.Tick(ctx, t0.Add(2*time.Minute+modelAskAgain))
	if got := modelPrompts(b); len(got) != 3 {
		t.Fatalf("an ask that did not take was not repeated: %q", got)
	}
}

func TestAFollowupSwitchesAnIdleSessionFirst(t *testing.T) {
	t.Parallel()
	for _, busy := range []bool{false, true} {
		f, boxes, _ := newFleet(t)
		f.modelPoll, f.modelWait = time.Millisecond, time.Second
		ctx := context.Background()
		b := boxes["agent-03"]
		live(b, "agent-03", "claude-opus-5-6", "Opus 5.6")
		_ = f.Assign(ctx, "agent-03", "T1", "operator", "", t0)
		if busy {
			b.obs.Sessions[0].Status = "busy"
		}
		live(b, "agent-03", "claude-opus-5-5", "Opus 5.5")
		b.mu.Lock()
		b.model = "Opus 5.5"
		b.mu.Unlock()
		f.Tick(ctx, t0)
		b.mu.Lock()
		b.calls = nil
		b.mu.Unlock()
		if err := f.Followup(ctx, "T1", "karmax", "more", t0.Add(time.Second)); err != nil {
			t.Fatal(err)
		}
		calls := slices.DeleteFunc(b.snapshotCalls(), func(c string) bool { return strings.HasPrefix(c, "peek ") })
		if busy && (len(calls) != 1 || !strings.HasPrefix(calls[0], "relay")) {
			t.Errorf("mid-turn: %q, want the follow-up alone", calls)
		}
		if !busy && (len(calls) != 2 || calls[0] != "prompt /model opus" || !strings.HasPrefix(calls[1], "relay")) {
			t.Errorf("idle: %q, want /model opus, then the follow-up", calls)
		}
	}
}

// The model of the session before is not taken for a fresh one's: that starts on the agent's default.
func TestAFreshSessionsModelIsNotTheLastOnes(t *testing.T) {
	t.Parallel()
	f, boxes, _ := newFleet(t)
	f.modelPoll, f.modelWait = time.Millisecond, time.Second
	ctx := context.Background()
	b := boxes["agent-03"]
	live(b, "agent-03", "claude-sonnet-5-6", "Sonnet 5.6")
	f.Tick(ctx, t0)
	b.mu.Lock()
	b.obs.Sessions[0].SessionID, b.calls, b.model = "s-new", nil, "opus" // its status line has not been drawn yet
	b.mu.Unlock()
	st := f.State("agent-03")
	st.SessionID = "" // rotated
	f.setState(st)
	f.Tick(ctx, t0.Add(time.Minute))
	if st := f.State("agent-03"); st.SessionID != "s-new" || st.Phase != reconcile.Standby {
		t.Fatalf("state = %+v", st)
	}
	if _, err := f.Run(ctx, RunRequest{Brief: "do a thing", Model: "sonnet", Agent: "agent-03"}, t0.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if got := modelPrompts(b); !slices.Contains(got, "/model sonnet") {
		t.Fatalf("prompts = %q: the brief went in on the default", got)
	}
}

func TestAModelTheFleetCannotCheckIsRefused(t *testing.T) {
	t.Parallel()
	for m, ok := range map[string]bool{"opus": true, "Sonnet": true, "haiku": true, "fable": true, "opus[1m]": true,
		"claude-fable-5-2": true, "claude-opus-5-5[1m]": true, "opusplan": false, "best": false, "default": false, "gpt-9": false, "claude-9": false} {
		if _, err := NormalizeModel(m); (err == nil) != ok {
			t.Errorf("NormalizeModel(%q): %v", m, err)
		}
	}
}

// agent-05 lists sonnet alone: nothing set never means opus there.
func TestTheBuiltInDefaultIsOneTheAgentMayRun(t *testing.T) {
	t.Parallel()
	f, _, _ := newFleet(t)
	for name, want := range map[string]string{"agent-03": "opus", "agent-05": "sonnet"} {
		if r, err := f.Model(name); err != nil || r.Wanted != want || r.Default != want {
			t.Errorf("%s: %+v, %v; want %s", name, r, err, want)
		}
	}
}

// Nothing is typed under a person's hands: by the tick, by a follow-up, or by a brief, which then does not go in.
func TestNoModelIsTypedUnderAPersonsHands(t *testing.T) {
	t.Parallel()
	for _, why := range []string{"a client is attached to its pane", "a draft stands in its input box"} {
		f, boxes, out := newFleet(t)
		f.modelPoll, f.modelWait = time.Millisecond, 20*time.Millisecond
		ctx := context.Background()
		b := boxes["agent-03"]
		live(b, "agent-03", "claude-opus-5-5", "Opus 5.5")
		b.mu.Lock()
		b.model, b.taken = "Opus 5.5", why
		b.obs.Attached = strings.Contains(why, "attached")
		b.mu.Unlock()
		f.Tick(ctx, t0)
		f.Tick(ctx, t0.Add(time.Minute))
		if _, err := f.Run(ctx, RunRequest{Brief: "do a thing", Model: "sonnet", Agent: "agent-03", Task: "T-hands"}, t0.Add(time.Minute)); err == nil || !strings.Contains(err.Error(), why) {
			t.Errorf("%s: a brief: err = %v", why, err)
		}
		_ = f.Assign(ctx, "agent-03", "T1", "operator", "", t0.Add(time.Minute))
		if err := f.Followup(ctx, "T1", "karmax", "more", t0.Add(time.Minute)); err != nil {
			t.Fatal(err)
		}
		if got := modelPrompts(b); len(got) != 0 {
			t.Errorf("%s: typed %q", why, got)
		}
		// A draft nobody is attached to would hold the model back unseen.
		if want := strings.Contains(why, "draft"); (len(out.alerts) == 1) != want || len(out.alerts) > 1 {
			t.Errorf("%s: alerts = %q", why, out.alerts)
		}
		b.mu.Lock()
		b.taken, b.obs.Attached = "", false
		b.mu.Unlock()
		f.Tick(ctx, t0.Add(2*time.Minute))
		if got := modelPrompts(b); !slices.Equal(got, []string{"/model opus"}) {
			t.Errorf("%s, then gone: typed %q", why, got)
		}
	}
}

func TestAModelPickedByHandStaysUntilTheNextBrief(t *testing.T) {
	t.Parallel()
	f, boxes, _ := newFleet(t)
	f.modelPoll, f.modelWait = time.Millisecond, time.Second
	ctx := context.Background()
	b := boxes["agent-03"]
	attached := func(is bool) { b.mu.Lock(); b.obs.Attached = is; b.mu.Unlock() }
	live(b, "agent-03", "claude-opus-5-6", "Opus 5.6")
	attached(true)
	f.Tick(ctx, t0)
	live(b, "agent-03", "claude-sonnet-5-6", "Sonnet 5.6")
	b.mu.Lock()
	b.model = "Sonnet 5.6"
	b.mu.Unlock()
	f.Tick(ctx, t0.Add(time.Minute))
	attached(false)
	f.Tick(ctx, t0.Add(2*time.Minute))
	f.Tick(ctx, t0.Add(time.Hour))
	_ = f.Assign(ctx, "agent-03", "T1", "operator", "", t0.Add(time.Hour))
	if err := f.Followup(ctx, "T1", "karmax", "more", t0.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if got := modelPrompts(b); len(got) != 0 {
		t.Fatalf("typed %q over a model picked by hand", got)
	}
	if err := f.setModelNow(ctx, "agent-03", "test"); err != nil { // what Run does before a brief
		t.Fatal(err)
	}
	if got := modelPrompts(b); !slices.Equal(got, []string{"/model opus"}) {
		t.Fatalf("a brief: typed %q", got)
	}
}

func TestTwoFollowupsInOneTickSwitchOnce(t *testing.T) {
	t.Parallel()
	f, boxes, _ := newFleet(t)
	f.modelPoll, f.modelWait = time.Millisecond, time.Second
	ctx := context.Background()
	b := boxes["agent-03"]
	live(b, "agent-03", "claude-opus-5-6", "Opus 5.6")
	_ = f.Assign(ctx, "agent-03", "T1", "operator", "", t0)
	live(b, "agent-03", "claude-opus-5-5", "Opus 5.5")
	b.mu.Lock()
	b.obs.Sessions[0].Status, b.model = "busy", "Opus 5.5"
	b.mu.Unlock()
	f.Tick(ctx, t0) // mid-turn: the tick types nothing
	st := f.State("agent-03")
	st.Phase = reconcile.Waiting
	f.setState(st)
	for range 2 {
		if err := f.Followup(ctx, "T1", "karmax", "more", t0.Add(time.Second)); err != nil {
			t.Fatal(err)
		}
	}
	if got := modelPrompts(b); !slices.Equal(got, []string{"/model opus"}) {
		t.Fatalf("typed %q, want /model opus once", got)
	}
}
