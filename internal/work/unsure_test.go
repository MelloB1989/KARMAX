package work_test

import (
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/work"
	"github.com/MelloB1989/karmax/internal/work/worktest"
)

// twoInOneChat is a chat with two live matters, and a message the router
// could not place between them.
func twoInOneChat(t *testing.T) (e *work.Engine, c *worktest.Clock, a, b work.Item, doubt work.Event) {
	e, c = worktest.New(t)
	a = must(e.Create(ctx, inChat("a1", "room"), nil))(t).Item
	c.Add(time.Minute)
	b = must(e.Create(ctx, inChat("b1", "room"), nil))(t).Item
	c.Add(time.Minute)
	doubt = inChat("doubt", "room", work.Ref{Kind: work.RefThread, Key: "t-doubt"})
	doubt.Audience, doubt.Severity, doubt.Outcome, doubt.At = "conv:gchat:visitor", "high", "the export is fixed", c.Now()
	return e, c, a, b, doubt
}

func TestAnUnsureEventGivesItsItemNothing(t *testing.T) {
	t.Parallel()
	e, c, a, _, doubt := twoInOneChat(t)
	doubt.Related = []work.Related{{Item: "w_elsewhere", P: 0.7}}
	p := must(e.AttachUnsure(ctx, doubt, a.ID, 0.6))(t)
	if p.How != work.Unsure || p.Item.ID != a.ID {
		t.Fatalf("placed %+v", p)
	}
	it := must(e.Get(ctx, a.ID))(t)
	if len(it.Refs) != 0 || it.Severity == "high" || it.Status != work.Open || it.Outcome != "" || len(it.Related) != 0 {
		t.Fatalf("an unsure event changed its item: %+v", it)
	}
	// A ref it carries leads nowhere: the next event with it is not matched.
	if p := must(e.Attach(ctx, inChat("later", "room", work.Ref{Kind: work.RefThread, Key: "t-doubt"})))(t); p.How != work.Unmatched {
		t.Fatalf("an unsure ref was a fact: %+v", p)
	}
	// Its sender's chat reads nothing of the item through it.
	_, err := e.View(ctx, a.ID, "conv:gchat:visitor")
	wantErr(t, err, work.ErrNotFound)
	if lines := must(e.Events(ctx, a.ID, "conv:gchat:visitor", 10))(t); len(lines) != 0 {
		t.Fatalf("the visitor reads %+v", lines)
	}
	// Nobody settles it for a day: it stays as it came.
	c.Add(25 * time.Hour)
	lines := must(e.Events(ctx, a.ID, "", 10))(t)
	if lines[0].EventID != "doubt" || lines[0].How != work.Unsure {
		t.Fatalf("after a day: %+v", lines[0])
	}
}

func TestAnUnsureEventNeverCrossesCompaniesOrWakesFinishedWork(t *testing.T) {
	t.Parallel()
	e, _, a, _, doubt := twoInOneChat(t)
	must(e.Finish(ctx, work.Finish{Item: a.ID, By: operator, Outcome: "done"}))(t)
	_, err := e.AttachUnsure(ctx, doubt, a.ID, 0.6)
	wantErr(t, err, work.ErrState)
	other := inChat("elsewhere", "another-room")
	_, err = e.AttachUnsure(ctx, other, a.ID, 0.6)
	if err == nil {
		t.Fatal("an unsure event joined an item of another chat on an island")
	}
}

func TestTheOwnerSettlesAnUnsureEvent(t *testing.T) {
	t.Parallel()
	for _, into := range []string{"this", "that", "new"} {
		t.Run(into, func(t *testing.T) {
			t.Parallel()
			e, _, a, b, doubt := twoInOneChat(t)
			must(e.AttachUnsure(ctx, doubt, a.ID, 0.6))(t)
			target := map[string]string{"this": a.ID, "that": b.ID, "new": ""}[into]
			got := must(e.Settle(ctx, a.ID, "doubt", target, operator))(t)
			switch into {
			case "this", "that":
				if got.ID != target || len(got.Refs) != 1 || got.Refs[0].Key != "t-doubt" {
					t.Fatalf("settled into %+v", got)
				}
			case "new":
				if got.ID == a.ID || got.ID == b.ID || got.Count != 1 || len(got.Refs) != 1 {
					t.Fatalf("split off %+v", got)
				}
			}
			line := must(e.Events(ctx, got.ID, "", 10))(t)[0]
			if line.EventID != "doubt" || line.How == work.Unsure {
				t.Fatalf("still unsure: %+v", line)
			}
			if into == "that" {
				if left := must(e.Get(ctx, a.ID))(t); left.Count != 1 {
					t.Fatalf("it left %d events behind", left.Count)
				}
			}
			_, err := e.Settle(ctx, got.ID, "doubt", got.ID, operator)
			wantErr(t, err, work.ErrState)
		})
	}
}

func TestOnlyTheOwnerSettles(t *testing.T) {
	t.Parallel()
	e, _ := worktest.New(t)
	a := must(e.Create(ctx, inChat("a1", "room"), nil))(t).Item
	must(e.Claim(ctx, work.Claim{Item: a.ID, By: task("t1")}))(t)
	must(e.AttachUnsure(ctx, inChat("doubt", "room"), a.ID, 0.6))(t)
	_, err := e.Settle(ctx, a.ID, "doubt", "", task("t2"))
	wantErr(t, err, work.ErrOwned)
	must(e.Settle(ctx, a.ID, "doubt", a.ID, task("t1")))(t)
}

func TestAnUnsureRefNeverHoldsAFinishedItemBack(t *testing.T) {
	t.Parallel()
	e, _, a, b, doubt := twoInOneChat(t)
	must(e.AttachUnsure(ctx, doubt, a.ID, 0.6))(t)
	must(e.Finish(ctx, work.Finish{Item: a.ID, By: operator, Outcome: "done"}))(t)
	// The thread the unsure event named goes on elsewhere, by a fact.
	must(e.Create(ctx, inChat("thread", "room", work.Ref{Kind: work.RefThread, Key: "t-doubt"}), nil))(t)
	// A was never on that thread, so it may come back into b.
	must(e.Join(ctx, a.ID, b.ID, operator))(t)
}
