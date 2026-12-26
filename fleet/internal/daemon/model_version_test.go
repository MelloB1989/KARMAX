package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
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
		b.obs.Attached, b.obs.Draft, b.obs.Taken = strings.Contains(why, "attached"), strings.Contains(why, "draft"), why
		b.mu.Unlock()
		f.Tick(ctx, t0)
		f.Tick(ctx, t0.Add(time.Minute))
		if _, err := f.Run(ctx, RunRequest{Brief: "do a thing", Model: "sonnet", Agent: "agent-03", Task: "T-hands"}, t0.Add(time.Minute)); err == nil || !strings.Contains(err.Error(), why) {
			t.Errorf("%s: a brief: err = %v", why, err)
		}
		if err := f.Assign(ctx, "agent-03", "T1", "operator", "a brief by hand", t0.Add(time.Minute)); err != nil {
			t.Fatal(err)
		}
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
		b.taken, b.obs.Attached, b.obs.Draft, b.obs.Taken = "", false, false, ""
		b.mu.Unlock()
		f.Tick(ctx, t0.Add(2*time.Minute))
		if got := modelPrompts(b); !slices.Equal(got, []string{"/model opus"}) {
			t.Errorf("%s, then gone: typed %q", why, got)
		}
	}
}

func TestAModelPickedByHandStaysUntilTheNextTask(t *testing.T) {
	t.Parallel()
	f, boxes, _ := newFleet(t)
	f.modelPoll, f.modelWait = time.Millisecond, time.Second
	ctx := context.Background()
	b := boxes["agent-03"]
	_ = f.Assign(ctx, "agent-03", "T1", "operator", "", t0)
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
	if err := f.Followup(ctx, "T1", "karmax", "more", t0.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if got := modelPrompts(b); len(got) != 0 {
		t.Fatalf("typed %q over a model picked by hand", got)
	}
	if err := f.Assign(ctx, "agent-03", "T2", "operator", "the next task", t0.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	calls := modelThenBrief(b)
	if calls = calls[1:]; len(calls) != 2 || calls[0] != "prompt /model opus" || !strings.Contains(calls[1], "the next task") { // the first is the follow-up
		t.Fatalf("the next task: %q, want /model opus, then its brief", calls)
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

// modelThenBrief is what reached a box, without the looks at its screen.
func modelThenBrief(b *box) []string {
	return slices.DeleteFunc(b.snapshotCalls(), func(c string) bool { return strings.HasPrefix(c, "peek ") })
}

// A standby agent on a model picked by hand takes the next task on its own, though the run names none.
func TestARunWithNoModelEndsAModelPickedByHand(t *testing.T) {
	t.Parallel()
	f, boxes, _ := newFleet(t)
	f.modelPoll, f.modelWait = time.Millisecond, time.Second
	ctx := context.Background()
	b := boxes["agent-03"]
	live(b, "agent-03", "claude-opus-5-6", "Opus 5.6")
	b.mu.Lock()
	b.obs.Attached = true
	b.mu.Unlock()
	f.Tick(ctx, t0)
	live(b, "agent-03", "claude-haiku-5-5", "Haiku 5.5")
	b.mu.Lock()
	b.model = "Haiku 5.5"
	b.mu.Unlock()
	f.Tick(ctx, t0.Add(time.Minute))
	b.mu.Lock()
	b.obs.Attached = false
	b.mu.Unlock()
	f.Tick(ctx, t0.Add(2*time.Minute))
	if got := modelPrompts(b); len(got) != 0 {
		t.Fatalf("typed %q before the task", got)
	}
	if _, err := f.Run(ctx, RunRequest{Brief: "do a thing", Agent: "agent-03"}, t0.Add(2*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if calls := modelThenBrief(b); len(calls) != 2 || calls[0] != "prompt /model opus" || !strings.HasPrefix(calls[1], "relay") {
		t.Fatalf("%q, want /model opus, then the brief", calls)
	}
}

// A run that names no model is not lost to a switch the screen does not show.
func TestARunWithNoModelGoesInWhenTheSwitchDoesNotShow(t *testing.T) {
	t.Parallel()
	f, boxes, _ := newFleet(t)
	f.modelPoll, f.modelWait = time.Millisecond, 20*time.Millisecond
	ctx := context.Background()
	b := boxes["agent-03"]
	live(b, "agent-03", "claude-opus-5-5", "Opus 5.5")
	f.Tick(ctx, t0)
	b.mu.Lock()
	b.starting, b.model = 1<<30, "Opus 5.5"
	b.mu.Unlock()
	if _, err := f.Run(ctx, RunRequest{Brief: "do a thing", Agent: "agent-03"}, t0); err != nil {
		t.Fatal(err)
	}
}

// twoOnSonnet is a fleet whose two agents may both run opus and show sonnet, standing by; agent-03 ranks first.
func twoOnSonnet(t *testing.T) (*Fleet, map[string]*box, *outbox) {
	t.Helper()
	f, boxes, out := newFleet(t)
	f.modelPoll, f.modelWait = time.Millisecond, 5*time.Second
	for _, n := range []string{"agent-03", "agent-05"} {
		a := f.cfg.Agents[n]
		a.Models, a.Model = []string{"sonnet", "opus"}, "sonnet"
		f.cfg.Agents[n] = a
		live(boxes[n], n, "claude-sonnet-5-6", "Sonnet 5.6")
		boxes[n].mu.Lock()
		boxes[n].model = "Sonnet 5.6"
		boxes[n].mu.Unlock()
		f.Tick(context.Background(), t0)
	}
	f.Tick(context.Background(), t0)
	if p := f.PickModel("", "opus", t0); p.Agent != "agent-03" {
		t.Fatalf("picked %q: %+v", p.Agent, p.Candidates)
	}
	return f, boxes, out
}

func TestPickPassesOverATakenPaneThatNeedsASwitch(t *testing.T) {
	t.Parallel()
	const draft = "a draft stands in its input box"
	f, boxes, _ := twoOnSonnet(t)
	ctx := context.Background()
	b := boxes["agent-03"]
	b.mu.Lock()
	b.taken, b.obs.Taken, b.obs.Draft = draft, draft, true
	b.mu.Unlock()
	f.Tick(ctx, t0.Add(time.Minute))
	p := f.PickModel("", "opus", t0.Add(time.Minute))
	i := slices.IndexFunc(p.Candidates, func(c Candidate) bool { return c.Agent == "agent-03" })
	if p.Agent != "agent-05" || p.Candidates[i].Eligible || !strings.Contains(p.Candidates[i].Why, draft) || !strings.Contains(p.Candidates[i].Why, "/model opus") {
		t.Fatalf("picked %q; agent-03: %+v", p.Agent, p.Candidates[i])
	}
	// It runs sonnet already: a task on that needs no /model.
	if p := f.PickModel("", "sonnet", t0.Add(time.Minute)); p.Agent != "agent-03" {
		t.Errorf("for sonnet: picked %q", p.Agent)
	}
	if p := f.Pick("", t0.Add(time.Minute)); p.Agent != "agent-03" {
		t.Errorf("for no model: picked %q", p.Agent)
	}
	rep, err := f.Run(ctx, RunRequest{Brief: "do a thing", Model: "opus"}, t0.Add(time.Minute))
	if err != nil || rep.Agent != "agent-05" || b.takenLooks != 0 {
		t.Fatalf("run: %+v, %v, %d looks at agent-03", rep, err, b.takenLooks)
	}
	// Gone: eligible again at the next tick.
	b.mu.Lock()
	b.taken, b.obs.Taken, b.obs.Draft = "", "", false
	b.mu.Unlock()
	f.Tick(ctx, t0.Add(2*time.Minute))
	if p := f.PickModel("", "opus", t0.Add(2*time.Minute)); p.Agent != "agent-03" {
		t.Errorf("after the draft: picked %q", p.Agent)
	}
}

// The pane is taken between the last tick and the brief: the next agent takes the task, at once.
func TestARunGoesToTheNextAgentWhenThePaneIsTakenAfterThePick(t *testing.T) {
	t.Parallel()
	const why = "a client is attached to its pane"
	for _, attach := range []bool{false, true} {
		f, boxes, _ := twoOnSonnet(t)
		ctx := context.Background()
		b := boxes["agent-03"]
		b.mu.Lock()
		b.taken = why
		b.mu.Unlock()
		start := time.Now()
		rep, err := f.Run(ctx, RunRequest{Brief: "do a thing", Model: "opus", Task: "T-next", Attach: attach}, t0)
		if err != nil || rep.Agent != "agent-05" || rep.Task != "T-next" {
			t.Fatalf("attach %v: %+v, %v", attach, rep, err)
		}
		if took := time.Since(start); took >= f.modelWait {
			t.Errorf("attach %v: it waited %s for agent-03", attach, took)
		}
		if tk, err := f.db.Task("T-next"); err != nil || tk.Agent != "agent-05" || !tk.Closed.IsZero() {
			t.Errorf("attach %v: task %+v, %v", attach, tk, err)
		}
		if st := f.State("agent-03"); st.Task != "" || len(modelThenBrief(b)) != 0 {
			t.Errorf("attach %v: agent-03 holds %q and got %q", attach, st.Task, modelThenBrief(b))
		}
		if got := modelPrompts(boxes["agent-05"]); !slices.Equal(got, []string{"/model opus"}) {
			t.Errorf("attach %v: agent-05 was typed %q", attach, got)
		}
	}
}

func TestARunWithEveryPaneTakenSaysSoAtOnce(t *testing.T) {
	t.Parallel()
	const why = "a draft stands in its input box"
	f, boxes, _ := twoOnSonnet(t)
	for _, n := range []string{"agent-03", "agent-05"} {
		boxes[n].mu.Lock()
		boxes[n].taken = why
		boxes[n].mu.Unlock()
	}
	start := time.Now()
	_, err := f.Run(context.Background(), RunRequest{Brief: "do a thing", Model: "opus"}, t0)
	if none := (*NoFreeAgent)(nil); !errors.As(err, &none) || strings.Count(err.Error(), why) != 2 || time.Since(start) >= f.modelWait {
		t.Fatalf("after %s: %v", time.Since(start), err)
	}
}

func TestARunThatNamesItsAgentWaitsForItAlone(t *testing.T) {
	t.Parallel()
	const why = "a draft stands in its input box"
	f, boxes, _ := twoOnSonnet(t)
	f.modelWait = 30 * time.Millisecond
	b := boxes["agent-03"]
	b.mu.Lock()
	b.taken, b.obs.Taken, b.obs.Draft = why, why, true
	b.mu.Unlock()
	f.Tick(context.Background(), t0)
	_, err := f.Run(context.Background(), RunRequest{Brief: "do a thing", Model: "opus", Agent: "agent-03", Task: "T-named"}, t0)
	if !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), why) || b.takenLooks < 2 {
		t.Fatalf("%v after %d looks", err, b.takenLooks)
	}
	if tk, err := f.db.Task("T-named"); err != nil || tk.Outcome != "undelivered" || len(modelThenBrief(boxes["agent-05"])) != 0 {
		t.Errorf("task %+v, %v; agent-05 got %q", tk, err, modelThenBrief(boxes["agent-05"]))
	}
}

// Once per draft, on whatever model the agent runs, and not while a person is there to see it.
func TestADraftNobodyIsAtIsToldOnce(t *testing.T) {
	t.Parallel()
	f, boxes, out := newFleet(t)
	ctx := context.Background()
	b := boxes["agent-03"]
	live(b, "agent-03", "claude-opus-5-6", "Opus 5.6") // its own default
	at := t0
	tick := func(draft, attached bool, n, want int) {
		t.Helper()
		b.mu.Lock()
		b.obs.Draft, b.obs.Attached = draft, attached
		b.mu.Unlock()
		for range n {
			at = at.Add(time.Minute)
			f.Tick(ctx, at)
		}
		if len(out.alerts) != want {
			t.Fatalf("alerts = %q, want %d", out.alerts, want)
		}
	}
	tick(true, true, 3, 0)  // being typed
	tick(true, false, 1, 1) // left there
	tick(true, false, 40, 1)
	tick(false, false, 1, 1)
	tick(true, false, 1, 1) // another, seen once: it may be a text on its way in
	tick(true, false, 5, 2)
	if !strings.Contains(out.alerts[0], "agent-03") || !strings.Contains(out.alerts[0], "draft") {
		t.Errorf("alert %q", out.alerts[0])
	}
}

// A plan task whose first agent's pane is taken stays working, on the next agent, and is not dispatched twice.
func TestAPlanTaskGoesToTheNextAgentWhenThePaneIsTaken(t *testing.T) {
	t.Parallel()
	f, boxes, _, _ := projectFleet(t, `milestones: [{id: m1, tasks: [{id: cart}]}]`)
	f.modelPoll, f.modelWait = time.Millisecond, 5*time.Second
	ctx := context.Background()
	for _, w := range f.cfg.Workers() {
		b := boxes[w.Name]
		live(b, w.Name, "claude-haiku-5-5", "Haiku 5.5")
		b.mu.Lock()
		b.model, b.taken = "Haiku 5.5", "a client is attached to its pane" // the tick types nothing
		b.mu.Unlock()
		f.Tick(ctx, t0)
	}
	first := f.Pick("", t0).Agent
	for _, w := range f.cfg.Workers() {
		if w.Name != first {
			boxes[w.Name].mu.Lock()
			boxes[w.Name].taken = ""
			boxes[w.Name].mu.Unlock()
		}
	}
	if _, err := f.AddProject(ctx, fleetapi.ProjectAdd{ID: "shop", Repo: "shop"}, t0); err != nil {
		t.Fatal(err)
	}
	f.advance(ctx, "shop", t0.Add(time.Minute))
	pt := planTask(t, f, "cart")
	agent, _ := onPlanTask(t, f, "cart")
	if pt.State != ledger.PlanWorking || pt.Tries != 0 || agent == first || boxes[first].takenLooks < 2 {
		t.Fatalf("plan task %+v on %s; first pick %s, looked at %d times", pt, agent, first, boxes[first].takenLooks)
	}
	if tasks, _ := f.db.Tasks(false, "", 0); len(tasks) != 1 {
		t.Fatalf("%d fleet tasks, want one: %+v", len(tasks), tasks)
	}
}

// A secret granted ahead to the task's id goes with it to the next agent, and nobody hears of a close; with no agent left
// the task closes undelivered and its grant ends.
func TestAPassedOverTaskKeepsItsGrants(t *testing.T) {
	t.Parallel()
	const why = "a client is attached to its pane"
	for _, both := range []bool{false, true} {
		f, boxes, _ := twoOnSonnet(t)
		putSecret(t, f, "openai", apiKey)
		if err := f.SecretGrant("openai", "T-key", "", "operator", 0, t0); err != nil {
			t.Fatal(err)
		}
		if g := grantsOf(t, f); len(g) != 1 {
			t.Fatalf("grants before: %+v", g)
		}
		for _, n := range []string{"agent-03", "agent-05"} {
			boxes[n].mu.Lock()
			if n == "agent-03" || both {
				boxes[n].taken = why
			}
			boxes[n].mu.Unlock()
		}
		rep, err := f.Run(context.Background(), RunRequest{Brief: "x", Model: "opus", Task: "T-key", From: "operator", AdminWork: true}, t0)
		evs, e := f.Events(EventsQuery{Kinds: []string{"fleet.close"}})
		if e != nil {
			t.Fatal(e)
		}
		if both {
			if g := grantsOf(t, f); !errors.Is(err, ErrConflict) || len(g) != 0 || len(evs) != 1 {
				t.Errorf("no agent left: %v, grants %+v, %d fleet.close", err, g, len(evs))
			}
			continue
		}
		if err != nil || rep.Agent != "agent-05" {
			t.Fatalf("%+v, %v", rep, err)
		}
		if g := grantsOf(t, f); len(g) != 1 || len(evs) != 0 {
			t.Errorf("passed over: grants %+v, fleet.close %+v", g, evs)
		}
		if v, err := f.SecretRead("agent-05", "openai", t0); err != nil || string(v) != apiKey {
			t.Errorf("agent-05 cannot read it: %v", err)
		}
		if _, err := f.SecretRead("agent-03", "openai", t0); err == nil {
			t.Error("agent-03, passed over, reads it")
		}
	}
}
