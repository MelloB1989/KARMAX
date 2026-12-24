package workclaim

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"go.uber.org/zap"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/comms"
	"github.com/MelloB1989/karmax/internal/comms/commstest"
	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/internal/tools/builtin"
	"github.com/MelloB1989/karmax/internal/work"
)

// Independent review of "one matter, one session": each test states what
// should hold and fails where it does not.

func reviewRig(t *testing.T) *rig {
	r := oneRig(t)
	comms.SetAnswerCheck(func(ctx context.Context, event, who, text string) (bool, string, string, error) {
		return r.Speak(ctx, event, who, text)
	})
	t.Cleanup(func() { comms.SetAnswerCheck(nil) })
	return r
}

// answeredByOwner puts question q1 on work a task has (every owner at the wire,
// as oneRig has it), and lets the owner answer it: from here today's route may send nothing about it.
func answeredByOwner(t *testing.T) *rig {
	r := reviewRig(t)
	it := r.owned("e0", task)
	r.arrive(it, "q1", Arrival{Person: true, Chat: "conv:wa:g"})
	if !r.may("q1", WhoOwner) {
		t.Fatal("the owner may not answer")
	}
	if r.may("q1", WhoRoute) {
		t.Fatal("setup: today's route is not held back")
	}
	return r
}

func reviewManager(t *testing.T, r *rig, ch comms.Channel) *comms.Manager {
	m := comms.NewManager(bus.NewLog(r.st, store.DefaultWorkspace, zap.NewNop()), r.st, zap.NewNop())
	if err := m.Register(ch, "agent"); err != nil {
		t.Fatal(err)
	}
	return m
}

func TestReviewCommsSendToolPassesTheWire(t *testing.T) {
	r := answeredByOwner(t)
	ch := commstest.New("c", "fake")
	m := reviewManager(t, r, ch)
	tool := &builtin.CommsSendTool{SendFunc: m.Send} // as runtime.go wires it
	ctx := comms.AnsweringFor(t.Context(), WhoRoute, "q1")
	_, _ = tool.Execute(ctx, map[string]any{"channel_id": "c", "target": "chat", "content": "a second answer"})
	if n := len(ch.Sent()); n != 0 {
		t.Errorf("today's route sent %d message(s) after the owner answered: %+v", n, ch.Sent())
	}
}

func TestReviewThreadPostPassesTheWire(t *testing.T) {
	r := answeredByOwner(t)
	ch := commstest.NewThreaded("c", "fake")
	m := reviewManager(t, r, ch)
	_, _ = m.PostThread(comms.AnsweringFor(t.Context(), WhoRoute, "q1"), "c", "chat", "th", "a second answer")
	if n := len(ch.Sent()); n != 0 {
		t.Errorf("a thread post went out after the owner answered: %+v", ch.Sent())
	}
}

type filesSent struct {
	*commstest.Channel
	n int
}

func (f *filesSent) SendFile(context.Context, string, string, []byte) error { f.n++; return nil }

// SendFile takes no context, so no caller can say what a file answers.
func TestReviewSendFilePassesTheWire(t *testing.T) {
	r := answeredByOwner(t)
	ch := &filesSent{Channel: commstest.New("c", "fake")}
	m := reviewManager(t, r, ch)
	path := filepath.Join(t.TempDir(), "a.txt")
	if err := os.WriteFile(path, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	asked := 0
	comms.SetAnswerCheck(func(context.Context, string, string, string) (bool, string, string, error) {
		asked++
		return false, "the owner", "", nil
	})
	_ = m.SendFile("", "c", "chat", path)
	if asked == 0 && ch.n != 0 {
		t.Errorf("a file went out and nobody was asked")
	}
}

func reviewSend(t *testing.T, ctx context.Context, fail error, sent *int) error {
	return comms.Guarded(ctx, comms.Outgoing{Service: "sim", Target: "chat", Text: "an answer"}, func(context.Context) error {
		if fail == nil {
			*sent++
		}
		return fail
	})
}

// The owner's send fails after the row says answered: somebody must still
// answer, or the operator must hear of it.
func TestReviewAFailedSendIsNotAnAnswer(t *testing.T) {
	r := reviewRig(t)
	it := r.owned("e0", task)
	r.arrive(it, "q1", Arrival{Person: true, Chat: "conv:wa:g"})
	sent := 0
	if err := reviewSend(t, comms.AnsweringFor(t.Context(), WhoOwner, "q1"), errors.New("provider down"), &sent); err == nil {
		t.Fatal("the send should fail")
	}
	r.tick(time.Hour)
	r.tick(time.Hour)
	t.Logf("row %+v; routed %q; pages %q", func() ActorRow { x, _ := r.Who("q1"); return x }(), r.routed, r.pages)
	err := reviewSend(t, comms.AnsweringFor(t.Context(), WhoRoute, "q1"), nil, &sent)
	if sent == 0 && len(r.routed) == 0 && len(r.pages) == 0 {
		t.Errorf("nothing reached the person, today's route was not given it, the operator was not paged; route's own send: %v", err)
	}
}

// A turn over two coalesced messages marks only the first one answered.
func TestReviewABatchAnswerCoversEveryEvent(t *testing.T) {
	r := reviewRig(t)
	it := r.owned("e0", task)
	r.wire = func(o work.Owner) bool { return o.Kind != work.Fleet }
	r.restart()
	r.arrive(r.owned("e0-fleet", fleet), "q1", Arrival{Person: true, Chat: "conv:wa:g"}) // today's route's
	r.arrive(it, "q2", Arrival{Person: true, Chat: "conv:wa:g"})                         // the owner's
	sent := 0
	if err := reviewSend(t, comms.AnsweringFor(t.Context(), WhoRoute, "q1", "q2"), nil, &sent); err != nil {
		t.Fatal(err)
	}
	if r.may("q2", WhoOwner) {
		t.Error("today's route answered q1 and q2 in one message, and the owner may still answer q2")
	}
}

// An agent turn and an answering loop on one event are both "route".
func TestReviewTheAgentAndALoopAnswerOnce(t *testing.T) {
	r := reviewRig(t)
	r.wire = func(o work.Owner) bool { return o.Kind == work.Orchestrator }
	r.restart()
	r.arrive(r.owned("e0", fleet), "q1", Arrival{Person: true, Chat: "conv:wa:g"})
	sent := 0
	for _, text := range []string{"the agent's answer", "the loop's answer"} {
		_ = comms.Guarded(comms.AnsweringFor(t.Context(), WhoRoute, "q1"), comms.Outgoing{Service: "sim", Target: "chat", Text: text},
			func(context.Context) error { sent++; return nil })
	}
	if sent != 1 {
		t.Errorf("two speakers called route sent %d answers", sent)
	}
}

// Today's route has a question (and its turn is running); a join then moves
// it to an owned item. The row today's route wrote has no Due, so the new
// owner is given it with no time left and today's route is given it again.
func TestReviewAJoinDoesNotGiveTheRouteItsEventTwice(t *testing.T) {
	r := reviewRig(t)
	r.wire = func(o work.Owner) bool { return o.Kind == work.Orchestrator }
	r.restart()
	from := r.owned("w-q1", task)
	into := r.owned("e0-long", fleet)
	r.arrive(from, "q1", Arrival{Person: true, Chat: "conv:wa:g"})
	if v := r.Turn(t.Context(), "q1"); v != Acts {
		t.Fatal(v)
	}
	if _, err := r.rec.Join(t.Context(), from.ID, into.ID, work.Actor{Kind: work.Operator, Session: "op"}); err != nil {
		t.Fatal(err)
	}
	r.tick(time.Minute)
	r.tick(time.Minute)
	if len(r.routed) != 0 {
		for _, g := range r.given {
			t.Logf("given %s %s: %s", g.to, g.m.Kind, g.m.Say)
		}
		t.Errorf("today's route, already on q1, was given it again: %q", r.routed)
	}
}
