package runtime

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/MelloB1989/karmax/internal/circle"
	"github.com/MelloB1989/karmax/internal/memory"
	"github.com/MelloB1989/karmax/internal/tools"
	"github.com/MelloB1989/karmax/pkg/loopkit"
	"go.uber.org/zap"
)

func review2Kit(rt *KarmaxRuntime, src memory.Source) *loopKit {
	payload := map[string]any{"event_kind": "comms.message", "channel_type": src.Channel, "karmax_channel_id": src.Account,
		"channel_id": src.Chat, "sender_id": src.Person}
	return &loopKit{rt: rt, loopName: "triage", trigger: loopkit.Trigger{Kind: loopkit.TriggerEvent, Payload: payload}}
}

// Review 2: a loop's classification and summary calls do not ask the circle:
// every chat's text goes to one warm session per loop, unconfined.
func TestReview2ALoopsGatewayIsNotSharedBetweenChats(t *testing.T) {
	r := newCircleRig(t, fakeLogin, false)
	rt := &KarmaxRuntime{log: zap.NewNop(), harness: r.host.sup, circles: r.host}
	for _, src := range []memory.Source{colleague, friend} {
		k := review2Kit(rt, src)
		if c := circle.FromSource(memory.WithSource(context.Background(), k.source())); c.Own() || c.Kind == circle.Unknown {
			t.Fatalf("not another circle's run: %+v", c)
		}
		if _, err := k.gatewayViaHarness(context.Background(), "classify: "+src.Chat); err != nil {
			t.Fatal(err)
		}
	}
	got := spawnsIn(t, r.spawns)
	if len(got) != 2 {
		t.Errorf("two people's messages went to %d session(s)", len(got))
	}
	for _, s := range got {
		if !slices.Contains(s.argv, "--restricted") {
			t.Error("a session reading another person's message is not confined")
			break
		}
	}
}

// Review 2: while no session can start, a loop is handed the fixed words as the
// model's answer, every time; before, it was told there is none (ok false) and
// took its own path.
func TestReview2ALoopIsToldThereIsNoAnswer(t *testing.T) {
	r := newCircleRig(t, "", false)
	rt := &KarmaxRuntime{log: zap.NewNop(), harness: r.host.sup, circles: r.host}
	words := 0
	for range 3 {
		s := &loopSession{rt: rt, loop: "triage", key: "chat:colleague", kind: circleKind, from: colleague}
		text, ok, err := s.Send(context.Background(), "Answer with JSON only: is this urgent?")
		if err == nil && ok && text == circleCantNow {
			words++
		}
	}
	if words != 0 {
		t.Errorf("the fixed words were given as the model's answer %d times in 3; the operator was told %d time(s)", words, len(r.told))
	}
}

// Review 2: every message during an outage is answered with the same words.
func TestReview2TheFixedWordsAreNotSentForEveryMessage(t *testing.T) {
	r := newCircleRig(t, "", false)
	words := 0
	for range 5 {
		turn, err := r.sender.Send(turnOf(team, "group", false), "agent:a", "agent", "chatter")
		if err == nil && turn.Text == circleCantNow {
			words++
		}
	}
	if words > 1 {
		t.Errorf("one group was given the fixed words %d times for 5 messages", words)
	}
}

// Review 2: the agent takes a webhook to one of KARMAX's own routes as the
// operator's; a loop's session on the same event is refused as nobody's.
func TestReview2ALoopOnKarmaxsOwnWebhookStillRuns(t *testing.T) {
	r := newCircleRig(t, fakeLogin, false)
	rt := &KarmaxRuntime{log: zap.NewNop(), harness: r.host.sup, circles: r.host}
	k := &loopKit{rt: rt, loopName: "ci", trigger: loopkit.Trigger{Kind: loopkit.TriggerWebhook,
		Payload: map[string]any{"route": "/ci", "body": "build done", "sender_verified": true}}}
	if _, ok, err := k.Session("ci", "agent").Send(context.Background(), "the build is done"); err != nil || !ok {
		t.Errorf("ok %v, err %v", ok, err)
	}
}

// Review 2: a loop answering a group and the agent answering it are one circle.
func TestReview2ALoopInAGroupUsesTheGroupsCircle(t *testing.T) {
	c := circle.FromSource(memory.WithSource(context.Background(), team))
	if want := circle.Of(team, "group", false); !c.Same(want) {
		t.Errorf("the loop's is %q, the group's %q", c.Key(), want.Key())
	}
}

// Review 2: what a circle may use changed; its live session keeps the old list.
func TestReview2ALiveSessionFollowsItsRights(t *testing.T) {
	r := newCircleRig(t, fakeLogin, false)
	send := func() {
		if _, err := r.sender.Send(turnOf(colleague, "dm", false), "agent:a", "agent", "hello"); err != nil {
			t.Fatal(err)
		}
	}
	send()
	r.host.tools = func(string) []tools.ToolManifest {
		return []tools.ToolManifest{{Name: "memory.retrieve", StartsNothing: true}}
	}
	send()
	got := spawnsIn(t, r.spawns)
	last := got[len(got)-1]
	if i := slices.Index(last.argv, "--allowedTools"); i < 0 || slices.ContainsFunc(last.argv[i:], func(a string) bool {
		return containsTool(a, "comms.send")
	}) {
		t.Errorf("after comms.send was taken away, %d spawn(s), and the live session still has it", len(got))
	}
}

func containsTool(list, name string) bool {
	return slices.Contains(strings.Split(list, ","), circle.ToolName(name))
}
