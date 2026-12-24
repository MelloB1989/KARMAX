package workroute

import (
	"errors"
	"testing"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/work"
)

func (g *rig) finish(id string) {
	g.t.Helper()
	if _, err := g.svc.Finish(g.t.Context(), work.Finish{Item: id, By: work.Actor{Kind: work.Operator}, Outcome: "mended"}); err != nil {
		g.t.Fatal(err)
	}
}

func (g *rig) stays(what, id string, finished bool) {
	g.t.Helper()
	it, err := g.svc.Get(g.t.Context(), id)
	if err != nil {
		g.t.Fatal(err)
	}
	if (it.Status == work.Done && it.Outcome == "mended") != finished {
		g.t.Errorf("%s: %s, outcome %q", what, it.Status, it.Outcome)
	}
}

// slack is a message of a channel's thread.
func (g *rig) slack(ts, text, thread string) bus.Event {
	m := map[string]any{"channel_type": "slack", "account": "sl", "karmax_channel_id": "sl", "reply_to_id": thread, "thread": thread, "in_thread": thread != "", "audience": "group"}
	e := bus.WithConversation(chatEvent(ts, "C1", "Asha", text, g.clock.Now(), m), bus.Conversation{Channel: "slack", ID: "sl/C1"})
	e.ID = "comms:sl:" + ts
	return e
}

// done is a finished item with a thread of its own.
func (g *rig) done() string {
	g.mapTo(work.AccountKey("slack", "sl"), "acme")
	none := say("", "", "", 0)
	id := g.raw(g.slack("1.0", "prod is slow", ""), none).Placed.Item.ID
	g.clock.Add(minute)
	g.raw(g.slack("2.0", "on it", "1.0"), none)
	g.finish(id)
	g.clock.Add(minute)
	return id
}

// Each is on the item, by a fact. None opens it unless the model says that it
// needs the work taken up again.
func TestAMessageOnFinishedWork(t *testing.T) {
	const pr = "https://github.com/acme/web/pull/7"
	for _, c := range []struct {
		text        string
		again       float64
		asked, open bool
	}{
		{"thanks", .1, true, false},
		{"thanks! " + pr, .1, true, false},
		{"it is slow again, please look", .9, true, true},
		{"just under the cut", Reopen - .01, true, false},
		{"\U0001F44D", .99, false, false},
		{"\U0001F64F\U0001F3FD !!", .99, false, false},
		{pr, .99, false, false},
		{"@Asha " + pr, .99, false, false},
	} {
		g := newRig(t)
		id := g.done()
		g.again = c.again
		res := g.raw(g.slack("3.0", c.text, "1.0"), say("", "", "", 0))
		if res.Placed.Item.ID != id || res.Placed.Reopened != c.open {
			t.Errorf("%q: on %s, reopened %v", c.text, res.Placed.Item.ID, res.Placed.Reopened)
		}
		if (len(g.agains) == 1) != c.asked || len(g.agains) > 1 {
			t.Errorf("%q: asked %d times", c.text, len(g.agains))
		}
		g.stays(c.text, id, !c.open)

		// The same message once more changes nothing and costs nothing.
		if res := g.raw(g.slack("3.0", c.text, "1.0"), say("", "", "", 0)); !res.Repeat {
			t.Errorf("%q: decided twice", c.text)
		}
		if len(g.agains) > 1 {
			t.Errorf("%q: asked again", c.text)
		}
		g.stays(c.text+", twice", id, !c.open)
	}
}

func TestAPullRequestNamedInThanksStaysFinished(t *testing.T) {
	g := newRig(t)
	id := g.route([]*step{say("gh:acme/web#7", "one", "Fix login", 0)}, 0).Placed.Item.ID
	g.finish(id)
	g.prefix = "b"
	g.clock.Add(minute)
	res := g.route([]*step{say("wa:acme/ops", "Ben", "thanks! https://github.com/acme/web/pull/7", 0)}, 0)
	if res.Placed.Item.ID != id {
		t.Errorf("it is not on the item: %+v", res.Decision)
	}
	g.stays("thanks with the address", id, true)
}

// A comment is a person's; the rest of what a system says of its object opens
// the item as before, without a question.
func TestWhatASystemSaysOfFinishedWork(t *testing.T) {
	for _, comment := range []bool{true, false} {
		g := newRig(t)
		id := g.route([]*step{say("gh:acme/web#7", "one", "Fix login", 0)}, 0).Placed.Item.ID
		g.finish(id)
		g.prefix = "b"
		g.clock.Add(minute)
		next := say("gh:acme/web#7", "one", "Fix login", 0)
		if comment {
			next.with("comment_author", "asha")
		}
		g.again = .1
		g.route([]*step{next}, 0)
		g.stays("a comment", id, comment)
		if (len(g.agains) == 1) != comment {
			t.Errorf("comment %v: asked %d", comment, len(g.agains))
		}
	}
}

// Nobody answers: the outcome stays, and the question is put later.
func TestAReopeningWaitsForTheModel(t *testing.T) {
	for _, needs := range []bool{true, false} {
		g := newRig(t)
		id := g.done()
		g.fail = errors.New("down")
		res := g.raw(g.slack("3.0", "it is slow again", "1.0"), say("", "", "", 0))
		if res.Decision.Reason != ReasonNoAnswer {
			t.Fatalf("%+v", res.Decision)
		}
		g.stays("no answer", id, true)

		g.fail = nil
		if needs {
			g.again = .9
		}
		g.clock.Add(2 * hour)
		g.restart(Tuned)
		if did, err := g.r.Reask(t.Context()); err != nil || !did {
			t.Fatalf("not asked again: %v %v", did, err)
		}
		g.stays("a late answer", id, !needs)
		if did, err := g.r.Reask(t.Context()); err != nil || did {
			t.Errorf("asked a third time: %v %v", did, err)
		}
	}
}
