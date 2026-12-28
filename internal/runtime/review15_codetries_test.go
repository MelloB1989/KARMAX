package runtime

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/store"
)

// review15Turn is a turn of the operator's in which no model calls the tool.
func review15Turn(c *chatOf, msg operatorAnswer) {
	tool := &proposalDecideTool{store: c.db, msg: msg, refused: c.m.refused,
		decide: func(store.StoredProposal, string, string, string) error { c.Error("decided"); return nil }}
	tool.first(context.Background())
}

// Ordinary talk to KARMAX while an approval waits is no try at its code. In
// none of these would the right code approve or refuse, were it where the
// number is; each test checks that first.
func TestReview15OrdinaryTalkIsNoTry(t *testing.T) {
	talk := []string{
		"ok, see you at 5 pm",
		"yes, call me at 5 pm",
		"send it to Dana by 5 pm",
		"no, 3 days is too long",
		"yes book BA 245",
		"ok, dinner is 4 days away",
		"thanks, the parcel is A4B29",
	}
	for _, said := range talk {
		t.Run(said, func(t *testing.T) {
			for _, r := range codeRuns(said) {
				if names("yes", r.read, said) || names("no", r.read, said) {
					t.Fatalf("%q would be an answer, so it has to count", r.words)
				}
			}
			c := newChat(t)
			p := c.pending("p1", "delete the old bucket", time.Hour)
			shownCode(c, p)
			review15Turn(c, said10(said, time.Now()))
			if n := wrongSoFar(p.ID); n != 0 {
				t.Errorf("counts as %d wrong code(s)", n)
			}
		})
	}
	t.Run("all of them, then the right code", func(t *testing.T) {
		c := newChat(t)
		p := c.pending("p1", "delete the old bucket", time.Hour)
		code := shownCode(c, p)
		for _, said := range talk {
			review15Turn(c, said10(said, time.Now()))
		}
		if ok, told := c.says(p, "yes "+code); !ok {
			t.Errorf("the operator's right code is refused: %s", told)
		}
	})
}

// What can never approve, because the words are not the operator's own, uses
// up no code either.
func TestReview15SomebodyElsesWordsAreNoTry(t *testing.T) {
	for name, make := range map[string]func(codes string) operatorAnswer{
		"forwarded": func(codes string) operatorAnswer {
			msg, yes := said10("yes "+codes, time.Now()), true
			msg.forwarded = &yes
			return msg
		},
		"a quote with no sure end": func(codes string) operatorAnswer {
			return said10("[replying to Dana: \"a] b\"] yes "+codes, time.Now())
		},
	} {
		t.Run(name, func(t *testing.T) {
			c := newChat(t)
			p := c.pending("p1", "delete the old bucket", time.Hour)
			code := shownCode(c, p)
			if told := c.answer(make(code), "approve", nil, p); told == "" {
				t.Fatal("the right code approves in it, so a wrong one has to count")
			}
			c = newChat(t)
			p = c.pending("p2", "delete the old bucket", time.Hour)
			code = shownCode(c, p)
			review15Turn(c, make(strings.Join(wrongOnes(code, wrongCodesMost), " ")))
			if n := wrongSoFar(p.ID); n != 0 {
				t.Errorf("counts as %d wrong codes", n)
			}
			if ok, told := c.says(p, "yes "+code); !ok {
				t.Errorf("the operator's right code is refused: %s", told)
			}
		})
	}
}

// A turn whose tools are lent again (a lane's or a stopped turn that runs
// again) answers the same message: it counts once.
func TestReview15AMessageCountsOnceThoughItsToolsAreLentAgain(t *testing.T) {
	setup := func(t *testing.T) (*asksFixture15, store.StoredProposal, store.StoredProposal) {
		a := newAsks(t, "shadow")
		a.rt.mirror = newChat(t).m
		a.rt.decideShown = func(p store.StoredProposal, _, _, by string) error {
			return a.rt.store.DecideProposalBy(p.ID, "approved", "", by)
		}
		var ps []store.StoredProposal
		for _, id := range []string{"p1", "p2"} {
			if err := a.rt.store.CreateProposal(store.StoredProposal{ID: id, AgentID: "main", Title: "Pay " + id, ProposedAction: "pay 5"}); err != nil {
				t.Fatal(err)
			}
			p, _ := a.rt.store.GetProposal(id)
			answerCode(*p)
			ps = append(ps, *p)
		}
		return &asksFixture15{a.rt, func(id, text string) bus.Event {
			e := a.said(ownChat)
			e.ID = id
			e.Payload["audience"], e.Payload["addressed_to_us"], e.Payload["content"] = "dm", true, text
			return e
		}}, ps[0], ps[1]
	}
	run := func(t *testing.T, f *asksFixture15, evt bus.Event, id string) {
		for _, tool := range f.rt.operatorTurnTools(evt) {
			if tool, ok := tool.(*proposalDecideTool); ok {
				if _, err := tool.Execute(t.Context(), map[string]any{"id": id, "decision": "approve"}); err != nil {
					t.Fatal(err)
				}
			}
		}
	}
	t.Run("a wrong code", func(t *testing.T) {
		f, p, _ := setup(t)
		evt := f.said("review15-wrong", "yes "+wrongOnes(approvalCodes.given("p1"), 1)[0])
		run(t, f, evt, p.ID)
		if n := wrongSoFar(p.ID); n != 1 {
			t.Fatalf("the first run counts %d, want 1", n)
		}
		run(t, f, evt, p.ID)
		if n := wrongSoFar(p.ID); n != 1 {
			t.Errorf("after the second run the one message counts %d", n)
		}
	})
	t.Run("the right code of one is no try at another", func(t *testing.T) {
		f, p, other := setup(t)
		evt := f.said("review15-right", "yes "+approvalCodes.given("p1"))
		run(t, f, evt, p.ID)
		if q, _ := f.rt.store.GetProposal(p.ID); q.Status != "approved" || wrongSoFar(other.ID) != 0 {
			t.Fatalf("the first run: %s, the other counts %d", q.Status, wrongSoFar(other.ID))
		}
		run(t, f, evt, p.ID)
		if n := wrongSoFar(other.ID); n != 0 {
			t.Errorf("after the second run the other approval counts %d wrong codes", n)
		}
	})
}

type asksFixture15 struct {
	rt   *KarmaxRuntime
	said func(id, text string) bus.Event
}

// A code tried in a message that the model takes for a no: the answer must not
// tell the right one from a wrong one unless the wrong one counts.
func TestReview15ANoDoesNotTellTheRightCodeForFree(t *testing.T) {
	c := newChat(t)
	p := c.pending("p1", "delete the old bucket", time.Hour)
	code := shownCode(c, p)
	say := func(code string) string {
		return c.answer(said10("please turn down "+code[:2]+" "+code[2:], time.Now()), "reject", nil, p)
	}
	wrong := say(wrongOnes(code, 1)[0])
	counted := wrongSoFar(p.ID)
	if right := say(code); counted == 0 && right != wrong {
		t.Errorf("a wrong code counts %d and is told %q; the right one is told %q", counted, wrong, right)
	}
}

// Control: pieces with no yes or no beside them decide nothing, whatever the
// model makes of them.
func TestReview15PiecesAloneDecideNothing(t *testing.T) {
	for _, decision := range []string{"approve", "reject"} {
		for _, form := range []string{"%", "about % then", "% please", "%?"} {
			c := newChat(t)
			p := c.pending("p1", "delete the old bucket", time.Hour)
			code := shownCode(c, p)
			said := strings.Replace(form, "%", code[:2]+" "+code[2:], 1)
			review15Turn(c, said10(said, time.Now()))
			c.answer(said10(said, time.Now()), decision, nil, p)
			if s := c.status(p); s != "pending" {
				t.Errorf("%q with %s: %s", said, decision, s)
			}
		}
	}
}
