package workroute

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/work"
)

// unsureRun routes the steps with Policy.Unsure on, or off, and answers the
// last result.
func unsureRun(t *testing.T, on bool, steps []*step) (*rig, Result) {
	t.Helper()
	g := newRig(t)
	g.restart(ruled(func(p *Policy) {
		p.Unsure, p.UnsureNew, p.UnsureWithin = on, UnsureNew, UnsureWithin
	}))
	var res Result
	for i := range steps {
		res = g.route(steps, i)
	}
	return g, res
}

// twoMatters: two matters alive in one chat, and a message the model is sure
// is not new but cannot place.
func twoMatters(last *step) []*step {
	return []*step{
		say("wa:acme/ops", "Asha", "the export to the bank is stuck", 0),
		say("wa:acme/ops", "Ben", "the coffee machine is broken again", 5*minute),
		last,
	}
}

func TestRuleUnsureKeepsTheMessageOnTheLikeliestItemOfItsChat(t *testing.T) {
	last := func() *step {
		return say("wa:acme/ops", "Asha", "any news on that?", 10*minute).scored(0, .6).scored(1, .5).newAt(.1)
	}
	g, res := unsureRun(t, true, twoMatters(last()))
	if res.Placed.Created || res.Decision.How != work.Unsure || res.Placed.How != work.Unsure || res.Decision.Reason != ReasonUnsure {
		t.Fatalf("not kept as unsure: created %v, how %s/%s, reason %q", res.Placed.Created, res.Decision.How, res.Placed.How, res.Decision.Reason)
	}
	if res.Placed.Item.ID != g.itemOf(g.id(0)) {
		t.Errorf("kept on %s, not on the likeliest item %s", res.Placed.Item.ID, g.itemOf(g.id(0)))
	}
	if !slices.Equal(res.Decision.Others, []string{g.itemOf(g.id(1))}) {
		t.Errorf("the other live item of the chat is not named: %v", res.Decision.Others)
	}
	if len(res.Decision.Links) > 0 {
		t.Errorf("an unsure message links items: %v", res.Decision.Links)
	}
	if _, res := unsureRun(t, false, twoMatters(last())); !res.Placed.Created {
		t.Errorf("switched off, the message joined (%s, %q)", res.Decision.How, res.Decision.Reason)
	}
}

func TestRuleUnsureOnlyWhereEveryConditionHolds(t *testing.T) {
	for name, last := range map[string]*step{
		"the model thinks it may be new": say("wa:acme/ops", "Asha", "any news on that?", 10*minute).scored(0, .6).scored(1, .5).newAt(.35),
		"the model does not say":         say("wa:acme/ops", "Asha", "any news on that?", 10*minute).scored(0, .6).scored(1, .5),
		"the chat was quiet too long":    say("wa:acme/ops", "Asha", "any news on that?", 31*minute).scored(0, .6).scored(1, .5).newAt(.1),
		"another chat":                   say("wa:acme/sales", "Asha", "any news on that?", 10*minute).scored(0, .6).scored(1, .5).newAt(.1),
		"another company":                say("wa:globex/ops", "Asha", "any news on that?", 10*minute).scored(0, .6).scored(1, .5).newAt(.1),
		"an unsigned sender":             say("wa:acme/ops", "Asha", "any news on that?", 10*minute).scored(0, .6).scored(1, .5).newAt(.1).with("sender_verified", false),
	} {
		t.Run(name, func(t *testing.T) {
			if _, res := unsureRun(t, true, twoMatters(last)); res.Decision.How == work.Unsure || !res.Placed.Created {
				t.Errorf("kept: how %s, reason %q, on %s", res.Decision.How, res.Decision.Reason, res.Placed.Item.ID)
			}
		})
	}
	// A clear answer is a join, never an unsure one.
	_, res := unsureRun(t, true, twoMatters(say("wa:acme/ops", "Asha", "any news on the export?", 10*minute).chose(0, .95).newAt(.02)))
	if res.Decision.How != work.Judged {
		t.Errorf("a clear join is %s", res.Decision.How)
	}
}

func TestRuleUnsureNeverTakesFinishedWorkUp(t *testing.T) {
	g := newRig(t)
	g.restart(ruled(func(p *Policy) { p.Unsure, p.UnsureNew, p.UnsureWithin = true, UnsureNew, UnsureWithin }))
	steps := twoMatters(say("wa:acme/ops", "Asha", "any news on that?", 10*minute).scored(0, .6).scored(1, .5).newAt(.1))
	g.route(steps, 0)
	g.route(steps, 1)
	if _, err := g.svc.Finish(t.Context(), work.Finish{Item: g.itemOf(g.id(0)), By: work.Actor{Kind: work.Operator, Session: "desk"}, Outcome: "sent"}); err != nil {
		t.Fatal(err)
	}
	if res := g.route(steps, 2); res.Decision.Reason == ReasonUnsure || res.Decision.Reason == ReasonRefused {
		t.Errorf("an unsure message was meant for finished work: %s, %q", res.Decision.How, res.Decision.Reason)
	}
}

// stickyUnsure routes with Sticky at 30 minutes and StickyUnsureWords at 8, or 0.
func stickyUnsure(t *testing.T, words int, steps []*step) Result {
	t.Helper()
	g := newRig(t)
	g.restart(ruled(func(p *Policy) { p.Sticky, p.StickyUnsureWords = 30*minute, words }))
	var res Result
	for i := range steps {
		res = g.route(steps, i)
	}
	return res
}

func TestRuleStickyKeepsALongStrangeMessageUnsure(t *testing.T) {
	with := func(text string) []*step {
		return []*step{
			say("wa:acme/ops", "Asha", "the export to the bank is stuck since the morning", 0),
			say("wa:acme/sales", "Ravi", "the price list is out", minute),
			say("wa:acme/sales", "Ravi", "the brochure is printed", minute),
			say("wa:acme/sales", "Ravi", "the flyers went out", minute),
			say("wa:acme/sales", "Ravi", "the poster is up", minute),
			say("wa:acme/ops", "Asha", text, 10*minute).scored(0, .4),
		}
	}
	long := "also could someone look at the parking passes for next week please"
	if res := stickyUnsure(t, StickyUnsureWords, with(long)); res.Decision.Reason != ReasonSticky || res.Decision.How != work.Unsure {
		t.Errorf("a long message sharing no rare word: %s, %q", res.Decision.How, res.Decision.Reason)
	}
	if res := stickyUnsure(t, 0, with(long)); res.Decision.How != work.Judged {
		t.Errorf("switched off, the join is %s", res.Decision.How)
	}
	if res := stickyUnsure(t, StickyUnsureWords, with("ok trying again now")); res.Decision.How != work.Judged {
		t.Errorf("a short message is %s", res.Decision.How)
	}
	if res := stickyUnsure(t, StickyUnsureWords, with("the bank export still fails with the same message after lunch")); res.Decision.How != work.Judged {
		t.Errorf("a long message that shares a rare word is %s", res.Decision.How)
	}
}

func TestRuleOldMattersKeepAPlace(t *testing.T) {
	steps := []*step{
		say("wa:acme/ops", "Kiran", "refund 4412 for the hotel booking", 0),
		say("wa:acme/ops", "Lena", "I will call the hotel about the refund", minute).chose(0, .95).joins(0),
		say("wa:acme/ops", "Asha", "the export to the bank is stuck", 13*time.Hour),
		say("wa:acme/ops", "Ben", "the coffee machine is broken", minute),
		say("wa:acme/ops", "Ravi", "the price list is out", minute),
		say("wa:acme/ops", "Mira", "the badge printer jams", minute),
	}
	run := func(old time.Duration, last *step) (*rig, Result) {
		g := newRig(t)
		g.restart(ruled(func(p *Policy) { p.Shortlist, p.OldAfter = 2, old }))
		all := append(append([]*step{}, steps...), last)
		var res Result
		for i := range all {
			res = g.route(all, i)
		}
		return g, res
	}
	offered := func(g *rig, _ string) bool {
		return slices.ContainsFunc(g.lastQuestion().OpenItems, func(it stateItem) bool {
			return slices.ContainsFunc(it.Messages, func(m stateMessage) bool { return strings.Contains(m.Says, "refund 4412") })
		})
	}
	for name, last := range map[string]*step{
		"its number":           say("wa:acme/ops", "Asha", "what became of 4412?", minute),
		"a person only it has": say("wa:acme/ops", "Asha", "did lena hear back?", minute),
	} {
		g, res := run(OldAfter, last)
		if !offered(g, g.id(0)) || res.Decision.OldPlace != g.itemOf(g.id(0)) {
			t.Errorf("%s: the old matter was not offered (old place %q)", name, res.Decision.OldPlace)
		}
		if g, _ := run(0, last); offered(g, g.id(0)) {
			t.Errorf("%s: switched off, the old matter was offered", name)
		}
	}
	g, res := run(OldAfter, say("wa:acme/ops", "Asha", "any update?", minute))
	if offered(g, g.id(0)) || res.Decision.OldPlace != "" {
		t.Errorf("an old matter the message does not name was offered")
	}
}
