package workroute

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/internal/work"
)

const minute = time.Minute

// A small day: facts, joins, links and a quote, in two companies.
func day() []*step {
	return []*step{
		say("wa:acme/ops", "Asha", "the monthly totals do not add up", 0),
		say("wa:globex/ops", "Ravi", "the monthly totals do not add up", 30*time.Second),
		say("wa:acme/ops", "Asha", "it is off by the refunds", minute).chose(0, .75).joins(0),
		say("gh:acme/web#7", "one", "Count refunds in totals", 5*minute).chose(0, .8).linked(0),
		say("gh:acme/web#7", "two", "Count refunds in totals", minute).fact(3),
		say("wa:acme/ops", "Ben", "also, who has the badge printer key?", 10*minute).chose(0, .2),
		say("wa:acme/ops", "Asha", "that one, the refunds", 3*minute).quotes(2).fact(0),
		say("mail:acme/t1", "Asha", "Totals and the badge printer", 20*minute).chose(0, .97).scored(5, .9).joins(0).linked(5),
	}
}

func check(t *testing.T, g *rig, steps []*step, ids []string, i int, res Result) {
	t.Helper()
	s := steps[i]
	want := res.Placed.Item.ID
	if s.wantJoin >= 0 {
		want = g.itemOf(ids[s.wantJoin])
	} else if !res.Placed.Created {
		t.Errorf("step %d %q joined %s (%s, %.2f), want a new item", i, s.text, res.Placed.Item.Title, res.Decision.How, res.Decision.P)
		return
	}
	if res.Placed.Item.ID != want || res.Decision.How != s.wantHow {
		t.Errorf("step %d %q: how %s, created %v, P %.2f; want %s to step %d", i, s.text, res.Decision.How, res.Placed.Created, res.Decision.P, s.wantHow, s.wantJoin)
	}
	var links []string
	for _, l := range res.Decision.Links {
		links = append(links, l.Item)
	}
	if len(links) != len(s.wantLinks) {
		t.Errorf("step %d %q: %d links, want %v", i, s.text, len(links), s.wantLinks)
		return
	}
	for _, w := range s.wantLinks {
		if !strings.Contains(strings.Join(links, " "), g.itemOf(ids[w])) {
			t.Errorf("step %d %q is not linked to step %d", i, s.text, w)
		}
	}
}

func run(t *testing.T, g *rig, steps []*step) []string {
	t.Helper()
	var ids []string
	for i := range steps {
		res := g.route(steps, i)
		ids = append(ids, g.id(i))
		check(t, g, steps, ids, i, res)
	}
	return ids
}

func TestADay(t *testing.T) {
	g := newRig(t)
	run(t, g, day())
	if n := len(g.routes()); n != len(day()) {
		t.Fatalf("%d route lines for %d events", n, len(day()))
	}
}

func TestFiveTimesTheSame(t *testing.T) {
	want := ""
	for i := range 5 {
		g := newRig(t)
		run(t, g, day())
		if i == 0 {
			want = g.groups()
		} else if got := g.groups(); got != want {
			t.Fatalf("run %d:\n%s\nwant\n%s", i, got, want)
		}
	}
}

// The model may answer differently the next time. The event may not.
func TestAnEventDeliveredTwice(t *testing.T) {
	g := newRig(t)
	steps := day()
	ids := run(t, g, steps)
	before, asked, lines := g.groups(), g.asked, len(g.routes())
	g.restart(Tuned)
	g.fail = errors.New("nobody may ask again")
	for i := range steps {
		ev := g.event(steps, i)
		if !g.send(steps[i], ev).Repeat {
			t.Errorf("%s was decided again", ids[i])
		}
	}
	if g.groups() != before || g.asked != asked || len(g.routes()) != lines {
		t.Fatalf("asked %d more, %d more lines\n%s", g.asked-asked, len(g.routes())-lines, g.groups())
	}
}

// crash fails one write of the record, as a crash at that point would.
type crash struct {
	*work.Engine
	at string
}

var errCrash = errors.New("crash")

func (c crash) AttachTo(ctx context.Context, ev work.Event, item string, p float64) (work.Placed, error) {
	if c.at == "before" {
		return work.Placed{}, errCrash
	}
	out, err := c.Engine.AttachTo(ctx, ev, item, p)
	if c.at == "after" && err == nil {
		err = errCrash
	}
	return out, err
}

func TestACrashReusesTheDecision(t *testing.T) {
	for _, at := range []string{"before", "after"} {
		t.Run(at, func(t *testing.T) {
			g := newRig(t)
			steps := day()[:3]
			g.route(steps, 0)
			g.route(steps, 1)
			g.clock.Add(steps[2].after)
			ev := g.event(steps, 2)
			g.cur = steps[2]
			g.r = New(crash{g.svc, at}, g.st, g.options(Tuned))
			if _, err := g.r.Route(context.Background(), ev); !errors.Is(err, errCrash) {
				t.Fatalf("no crash: %v", err)
			}
			g.restart(Tuned)
			g.fail = errors.New("nobody may ask again")
			res := g.send(steps[2], ev)
			if res.Decision.P != .75 || g.itemOf(ev.ID) != g.itemOf("comms:acme:e000") || len(g.routes()) != 3 {
				t.Fatalf("%+v, %d lines", res.Decision, len(g.routes()))
			}
		})
	}
}

func TestStoppingIsNotAnAnswer(t *testing.T) {
	g := newRig(t)
	steps := day()
	g.route(steps, 0)
	ctx, cancel := context.WithCancel(context.Background())
	g.onAsk, g.fail = cancel, context.Canceled
	g.clock.Add(minute)
	ev := g.event(steps, 2)
	if _, err := g.r.Route(ctx, ev); err == nil {
		t.Fatal("a stopped question was decided")
	}
	g.onAsk, g.fail = nil, nil
	if res := g.send(steps[2], ev); res.Decision.How != work.Judged {
		t.Fatalf("%+v", res.Decision)
	}
}

func TestOneEventFromTwoCallers(t *testing.T) {
	g := newRig(t)
	steps := day()
	g.route(steps, 0)
	g.clock.Add(minute)
	ev := g.event(steps, 2)
	g.cur = steps[2]
	asked := g.asked
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := g.r.Route(context.Background(), ev); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if g.asked-asked != 1 || len(g.routes()) != 2 {
		t.Fatalf("%d questions, %d lines", g.asked-asked, len(g.routes()))
	}
}

func TestTwoCompaniesOneSentence(t *testing.T) {
	for _, companies := range [][2]string{{"acme", "globex"}, {"?a", "?b"}, {"acme", "?b"}} {
		g := newRig(t)
		steps := []*step{
			say("wa:"+companies[0]+"/ops", "Asha", "please resend the signed contract today", 0),
			// The model would join them if it were asked.
			say("wa:"+companies[1]+"/ops", "Ravi", "please resend the signed contract today", 30*time.Second).chose(0, .99),
		}
		run(t, g, steps)
		if g.asked != 0 {
			t.Fatalf("%v: the model was shown another company's work", companies)
		}
	}
}

// Two chats of an account nobody has mapped are two unknowns.
func TestAnUnknownCompanyIsNeverGuessed(t *testing.T) {
	g := newRig(t)
	run(t, g, []*step{
		say("wa:?a/ops", "Asha", "the lift is broken again", 0),
		say("wa:?a/sales", "Asha", "the lift is broken again", minute).chose(0, .99),
		say("wa:?a/ops", "Asha", "third floor", minute).chose(0, .9).joins(0), // one chat vouches for itself
	})
	// Two threads of one unmapped mailbox share a boundary, and still not an item.
	run(t, newRig(t), []*step{
		say("mail:?a/t1", "Asha", "the lift is broken again", 0),
		say("mail:?a/t2", "Asha", "the lift is broken again", minute).chose(0, .99),
	})
}

func TestTheMedianOfThree(t *testing.T) {
	g := newRig(t)
	g.wobble = []float64{0, -.06, -.05}
	run(t, g, []*step{
		say("wa:acme/ops", "Asha", "the lift is broken again", 0),
		say("wa:acme/ops", "Asha", "somebody called about it", 10*minute).chose(0, .86).linked(0),
	})
	if g.asked != 3 {
		t.Fatalf("asked %d times", g.asked)
	}
}

func TestTheShortlistIsFixedAndFull(t *testing.T) {
	var before string
	for range 3 {
		g := newRig(t)
		var steps []*step
		for i := range 20 {
			steps = append(steps, say(fmt.Sprintf("wa:acme/c%02d", i), "Asha", fmt.Sprintf("matter number %d about the lift", i), minute))
		}
		steps = append(steps, say("wa:acme/c03", "Asha", "matter number 3 again", time.Hour).chose(3, .95).joins(3))
		run(t, g, steps)
		st := g.seen[len(g.seen)-1]
		var order []string
		for _, it := range st.OpenItems {
			order = append(order, it.Messages[0].Says)
		}
		if len(order) != 12 || order[0] != "matter number 3 about the lift" {
			t.Fatalf("shortlist %q", order)
		}
		if got := strings.Join(order, "|"); before == "" {
			before = got
		} else if got != before {
			t.Fatalf("another order:\n%s\n%s", got, before)
		}
	}
}

// Embeddings put the right item on the list when no word is shared; without
// them, or when they fail, the list still works.
func TestEmbeddingsAreOptional(t *testing.T) {
	for name, fail := range map[string]error{"there": nil, "failing": errors.New("down")} {
		t.Run(name, func(t *testing.T) {
			g := newRig(t)
			o := g.options(Tuned)
			o.Embed = func(_ context.Context, texts []string) ([][]float64, error) {
				out := make([][]float64, len(texts))
				for i, s := range texts {
					out[i] = []float64{1, 0}
					if strings.Contains(s, "elevator") || strings.Contains(s, "lift") {
						out[i] = []float64{0, 1}
					}
				}
				return out, fail
			}
			g.r = New(g.svc, g.st, o)
			steps := []*step{say("wa:acme/a", "Asha", "elevator stuck", 0)}
			for i := range 15 {
				steps = append(steps, say(fmt.Sprintf("wa:acme/b%d", i), "Ben", "printer ink order", minute))
			}
			last := say("wa:acme/z", "Cleo", "lift broken", minute).chose(0, .95)
			if fail == nil {
				last.joins(0)
			}
			run(t, g, append(steps, last))
		})
	}
}

// Nothing routing stores or logs holds a message's words.
func TestNoWordsAreKept(t *testing.T) {
	g := newRig(t)
	run(t, g, day())
	err := g.st.WorkRead(func(tx *store.WorkTx) error {
		for i := range day() {
			row, ok, err := tx.Decision(g.id(i))
			if err != nil || !ok {
				return fmt.Errorf("decision %d: %v %v", i, ok, err)
			}
			for _, w := range []string{"totals", "refunds", "badge"} {
				if strings.Contains(row.Doc, w) {
					t.Errorf("decision %d holds %q: %s", i, w, row.Doc)
				}
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	items, _ := g.svc.List(context.Background(), work.Query{})
	for _, it := range items {
		if it.Audience != work.AudienceOperator && strings.Contains(it.Title, "totals") {
			t.Errorf("title %q", it.Title)
		}
	}
}

// Judged to be about a finished matter, it is linked to it: only its own ref
// opens it again. A dropped one is not even offered.
func TestAFinishedMatterIsLinkedAndADroppedOneIsNot(t *testing.T) {
	by := work.Actor{Kind: work.Operator}
	for _, drop := range []bool{false, true} {
		g := newRig(t)
		steps := []*step{
			say("wa:acme/ops", "Asha", "the lift is broken", 0),
			say("wa:acme/ops", "Asha", "the lift stopped again", time.Hour).chose(0, .95),
		}
		item := g.route(steps, 0).Placed.Item.ID
		var err error
		if drop {
			_, err = g.svc.Drop(t.Context(), item, by, "not ours")
		} else {
			_, err = g.svc.Finish(t.Context(), work.Finish{Item: item, By: by, Outcome: "mended"})
		}
		if err != nil {
			t.Fatal(err)
		}
		if res := g.route(steps, 1); res.Decision.Chosen != "" || (len(res.Decision.Links) == 1) == drop {
			t.Errorf("dropped %v: %+v", drop, res.Decision)
		}
	}
}
