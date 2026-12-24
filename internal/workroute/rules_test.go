package workroute

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/work"
)

// ruled is Tuned with some of the rules being measured switched on.
func ruled(set func(*Policy)) Policy {
	p := Tuned
	set(&p)
	return p
}

// lastQuestion is what the model was last asked.
func (g *rig) lastQuestion() askState {
	g.t.Helper()
	if len(g.seen) == 0 {
		g.t.Fatal("the model was never asked")
	}
	return g.seen[len(g.seen)-1]
}

func TestRuleContextShowsTheChatBefore(t *testing.T) {
	long := strings.Repeat("the ledger import ", 40)
	steps := []*step{
		say("wa:acme/ops", "Asha", "the invoice run failed again", 0),
		say("wa:acme/sales", "Ravi", "the new price list is out", minute),
		say("wa:acme/ops", "Ben", "lunch at one?", minute),
		say("wa:acme/ops", "Asha", "who has the van keys", minute),
		say("wa:acme/ops", "Asha", long, minute),
		say("wa:acme/ops", "Ben", "any news on it?", 2*minute),
	}
	for _, on := range []bool{false, true} {
		g := newRig(t)
		g.restart(ruled(func(p *Policy) { p.Context = on }))
		for i := range steps {
			g.route(steps, i)
		}
		st := g.lastQuestion()
		raw, _ := json.Marshal(st)
		if !on {
			if st.Earlier != nil || strings.Contains(string(raw), "earlier_in_chat") || strings.Contains(string(raw), "this_chat") {
				t.Fatalf("switched off, the question shows the chat before: %s", raw)
			}
			continue
		}
		var says []string
		for _, m := range st.Earlier {
			says = append(says, m.Says)
		}
		want := []string{"who has the van keys", short(long, 280)}
		if len(says) != 3 || says[0] != "lunch at one?" || says[1] != want[0] || says[2] != want[1] {
			t.Fatalf("earlier in the chat: %q; want the three messages before, oldest first, cut at 280", says)
		}
		if st.Earlier[2].When == "" || !strings.Contains(st.Earlier[0].Where, "ops") {
			t.Errorf("earlier messages say neither where nor when: %+v", st.Earlier)
		}
		has, none := 0, 0
		for _, it := range st.OpenItems {
			switch {
			case it.ThisChat == "no message of new_event's chat":
				none++
				if !strings.Contains(it.Title+it.Messages[0].Where, "sales") {
					t.Errorf("%s has no message of the chat, but it is %+v", it.ID, it)
				}
			case strings.HasPrefix(it.ThisChat, "has a message of new_event's chat, ") && strings.HasSuffix(it.ThisChat, "before"):
				has++
			default:
				t.Errorf("item %s: this_chat %q", it.ID, it.ThisChat)
			}
		}
		if has != 4 || none != 1 {
			t.Errorf("%d items with a message of the chat and %d without, want 4 and 1", has, none)
		}
	}
}

func TestRuleChatTextReadsWhatTheTextFieldLacks(t *testing.T) {
	steps := []*step{
		say("gc:acme/room", "Asha", "the export to the bank is stuck", 0),
		say("gc:acme/room", "Ben", "", minute).with("card_text", "Export job 42 failed: the bank rejected the file"),
		say("gc:acme/room", "Ben", "", minute),
		say("gc:acme/room", "Ben", "", minute).with("attachments", []any{map[string]any{"name": "rejected.csv", "type": "text/csv"}}),
		say("gc:acme/room", "Ben", "", minute).with("quoted_text", "the export to the bank is stuck"),
	}
	for _, on := range []bool{false, true} {
		g := newRig(t)
		g.restart(ruled(func(p *Policy) { p.ChatText = on }))
		var said []string
		for i := range steps {
			g.route(steps, i)
			if i > 0 {
				said = append(said, g.lastQuestion().NewEvent.Says)
			}
		}
		if !on {
			for _, s := range said {
				if !strings.Contains(s, "Chat account:") {
					t.Fatalf("switched off, a message without text is no longer its header: %q", s)
				}
			}
			continue
		}
		for _, s := range said {
			if strings.Contains(s, "Chat account:") || strings.Contains(s, "From: ") {
				t.Errorf("the header is shown: %q", s)
			}
		}
		if !strings.Contains(said[0], "Export job 42 failed") {
			t.Errorf("the card's words are not read: %q", said[0])
		}
		if said[1] != noText {
			t.Errorf("a message with no words says %q, want %q", said[1], noText)
		}
		if !strings.Contains(said[2], "rejected.csv (text/csv)") {
			t.Errorf("the attachment is not named: %q", said[2])
		}
		if said[3] != noText {
			t.Errorf("quoted words are read as the sender's: %q", said[3])
		}
	}
}

func TestRuleChatTextLeavesTextAndMailAlone(t *testing.T) {
	g := newRig(t)
	g.restart(ruled(func(p *Policy) { p.ChatText = true }))
	steps := []*step{
		say("gc:acme/room", "Asha", "the export to the bank is stuck", 0),
		say("mail:acme/t1", "Ben", "Export to the bank", minute),
		say("gc:acme/room", "Ben", "still stuck", minute),
	}
	for i := range steps {
		g.route(steps, i)
	}
	if s := g.seen[0].NewEvent.Says; !strings.Contains(s, "Export to the bank") {
		t.Errorf("mail is read as %q", s)
	}
	if s := g.lastQuestion().NewEvent.Says; s != "still stuck" {
		t.Errorf("a chat message with text is read as %q", s)
	}
}

func TestRuleQuoteIDIsAFact(t *testing.T) {
	steps := []*step{
		say("gc:acme/room", "Asha", "the export to the bank is stuck", 0),
		say("gc:acme/room", "Ben", "the coffee machine is broken", minute),
		// A day later the quote is past QuoteFact, so without the rule it
		// is only a hint.
		say("gc:acme/room", "Asha", "done now", 26*time.Hour).quotes(0),
	}
	for _, on := range []bool{false, true} {
		g := newRig(t)
		g.restart(ruled(func(p *Policy) { p.QuoteIDFact = on }))
		var res Result
		for i := range steps {
			res = g.route(steps, i)
		}
		joined := !res.Placed.Created && res.Placed.Item.ID == g.itemOf(g.id(0))
		if on != (joined && res.Decision.How == work.Fact && res.Decision.Reason == ReasonQuote) {
			t.Errorf("rule %v: how %s, reason %q, joined %v", on, res.Decision.How, res.Decision.Reason, joined)
		}
		// Switched off, the id Google Chat gives is not read at all.
		notes := ""
		for _, it := range g.lastQuestion().OpenItems {
			notes += it.Note
		}
		if !on && strings.Contains(notes, "quote") {
			t.Errorf("switched off, the quoted id is read: %q", notes)
		}
	}
}

func TestRuleQuotedWordsAreOnlyAHint(t *testing.T) {
	steps := []*step{
		say("gc:acme/room", "Asha", "the export to the bank is stuck", 0),
		say("gc:acme/room", "Ben", "the coffee machine is broken", minute),
		say("gc:acme/room", "Asha", "done now", minute).quotesWords(0),
	}
	g := newRig(t)
	g.restart(ruled(func(p *Policy) { p.QuoteIDFact = true }))
	var res Result
	for i := range steps {
		res = g.route(steps, i)
	}
	if res.Decision.How == work.Fact || !res.Placed.Created {
		t.Fatalf("quoted words joined as %s", res.Decision.How)
	}
	notes := ""
	for _, it := range g.lastQuestion().OpenItems {
		notes += it.Note
	}
	if !strings.Contains(notes, "seems to quote words said in it") {
		t.Errorf("the quoted words are no hint: %q", notes)
	}
	if strings.Contains(g.lastQuestion().NewEvent.Says, "the export to the bank") {
		t.Errorf("the quoted words are shown as the sender's: %q", g.lastQuestion().NewEvent.Says)
	}
}

func TestRuleQuoteIDIsNoFactForAnUnsignedSender(t *testing.T) {
	steps := []*step{
		say("wa:acme/ops", "Asha", "the export to the bank is stuck", 0),
		say("wa:acme/ops", "Ben", "the coffee machine is broken", minute),
		say("wa:acme/ops", "Asha", "done now", 26*time.Hour).quotes(0).with("sender_verified", false),
	}
	g := newRig(t)
	g.restart(ruled(func(p *Policy) { p.QuoteIDFact = true }))
	var res Result
	for i := range steps {
		res = g.route(steps, i)
	}
	if res.Decision.How == work.Fact {
		t.Fatalf("an unsigned quote joined as a fact")
	}
}

// sticky routes the steps with the rule at 30 minutes, or off.
func sticky(t *testing.T, d time.Duration, steps []*step) (*rig, Result) {
	t.Helper()
	g := newRig(t)
	g.restart(ruled(func(p *Policy) { p.Sticky = d }))
	var res Result
	for i := range steps {
		res = g.route(steps, i)
	}
	return g, res
}

func TestRuleStickyJoinsTheRecentItemOfTheChat(t *testing.T) {
	steps := func() []*step {
		return []*step{
			say("wa:acme/ops", "Asha", "the export to the bank is stuck", 0),
			say("wa:acme/sales", "Ravi", "the price list is out", minute),
			// The model is unsure and would start something new.
			say("wa:acme/ops", "Asha", "ok trying again now", 20*minute).scored(0, .4),
		}
	}
	g, res := sticky(t, 30*minute, steps())
	if res.Placed.Created || res.Placed.Item.ID != g.itemOf(g.id(0)) || res.Decision.Reason != ReasonSticky || res.Decision.How != work.Judged {
		t.Fatalf("sticky: created %v, how %s, reason %q", res.Placed.Created, res.Decision.How, res.Decision.Reason)
	}
	if _, res := sticky(t, 0, steps()); !res.Placed.Created {
		t.Fatalf("switched off, the message joined (%s, %q)", res.Decision.How, res.Decision.Reason)
	}
	// Too long ago.
	late := steps()
	late[2].after = 31 * minute
	if _, res := sticky(t, 30*minute, late); !res.Placed.Created {
		t.Errorf("31 minutes later the message joined (%q)", res.Decision.Reason)
	}
}

func TestRuleStickyGivesWayToAClearAnswer(t *testing.T) {
	// The model clearly puts a new item ahead.
	_, res := sticky(t, 30*minute, []*step{
		say("wa:acme/ops", "Asha", "the export to the bank is stuck", 0),
		say("wa:acme/ops", "Asha", "unrelated: the coffee machine is broken", 5*minute).scored(0, .1),
	})
	if !res.Placed.Created {
		t.Errorf("a clear new matter joined the recent item (%q)", res.Decision.Reason)
	}
	// The model joins another item.
	g, res := sticky(t, 30*minute, []*step{
		say("mail:acme/t1", "Asha", "The coffee machine", 0),
		say("wa:acme/ops", "Asha", "the export to the bank is stuck", time.Hour),
		say("wa:acme/ops", "Asha", "the coffee machine is fixed", 5*minute).chose(0, .95).scored(1, .3),
	})
	if res.Placed.Item.ID != g.itemOf(g.id(0)) || res.Decision.Reason == ReasonSticky {
		t.Errorf("the model's clear join was overruled (%q)", res.Decision.Reason)
	}
}

func TestRuleStickyNeverAcrossChatsOrForTheUnsigned(t *testing.T) {
	// Another chat of the same company.
	_, res := sticky(t, 30*minute, []*step{
		say("wa:acme/ops", "Asha", "the export to the bank is stuck", 0),
		say("wa:acme/sales", "Asha", "ok trying again now", 5*minute).scored(0, .4),
	})
	if !res.Placed.Created {
		t.Errorf("a message of another chat joined (%q)", res.Decision.Reason)
	}
	// Another company, same chat name.
	_, res = sticky(t, 30*minute, []*step{
		say("wa:acme/ops", "Asha", "the export to the bank is stuck", 0),
		say("wa:globex/ops", "Asha", "ok trying again now", 5*minute).scored(0, .4),
	})
	if !res.Placed.Created {
		t.Errorf("a message of another company joined (%q)", res.Decision.Reason)
	}
	// An unsigned sender.
	_, res = sticky(t, 30*minute, []*step{
		say("wa:acme/ops", "Asha", "the export to the bank is stuck", 0),
		say("wa:acme/ops", "Asha", "ok trying again now", 5*minute).scored(0, .4).with("sender_verified", false),
	})
	if res.Decision.Reason == ReasonSticky || (!res.Placed.Created && res.Decision.How != work.Fact) {
		t.Errorf("an unsigned message joined by the rule (%s, %q)", res.Decision.How, res.Decision.Reason)
	}
}

func TestRuleStickyLeavesTwoLiveItemsToTheModel(t *testing.T) {
	_, res := sticky(t, 30*minute, []*step{
		say("wa:acme/ops", "Asha", "the export to the bank is stuck", 0),
		say("wa:acme/ops", "Ben", "the coffee machine is broken", 5*minute),
		say("wa:acme/ops", "Asha", "ok trying again now", 5*minute).scored(0, .4).scored(1, .3),
	})
	if !res.Placed.Created || res.Decision.Reason == ReasonSticky {
		t.Errorf("with two items alive in the chat the rule chose (%q)", res.Decision.Reason)
	}
}

func TestRuleNoAskSystem(t *testing.T) {
	steps := []*step{
		say("wa:acme/ops", "Asha", "the site is slow", 0),
		say("alarm:acme/cpu-high", "", "CPU high on web-1", minute),
		say("alarm:acme/cpu-high", "", "CPU high on web-1", minute).fact(1),
		say("task:acme/t_9", "", "nightly build finished", minute),
	}
	for _, on := range []bool{false, true} {
		g := newRig(t)
		g.restart(ruled(func(p *Policy) { p.NoAskSystem = on }))
		asked := 0
		for i := range steps {
			before := g.asked
			res := g.route(steps, i)
			if i == 2 && (res.Placed.Created || res.Decision.How != work.Fact) {
				t.Errorf("rule %v: the same alarm did not join by fact", on)
			}
			if i != 2 {
				asked += g.asked - before
				if on && res.Decision.Reason != ReasonSystem && i > 0 {
					t.Errorf("rule %v: step %d placed for %q", on, i, res.Decision.Reason)
				}
			}
		}
		if on != (asked == 0) {
			t.Errorf("rule %v: the model was asked %d times about system events", on, asked)
		}
	}
}

func TestRuleCandidates(t *testing.T) {
	var steps []*step
	for _, w := range strings.Fields("alpha bravo charlie delta echo foxtrot golf hotel india juliet kilo lima mike november") {
		steps = append(steps, say("wa:acme/ops", "Asha", "the "+w+" report", minute))
	}
	for _, n := range []int{Shortlist, 6} {
		g := newRig(t)
		g.restart(ruled(func(p *Policy) { p.Shortlist = n }))
		for i := range steps {
			g.route(steps, i)
		}
		if got := len(g.lastQuestion().OpenItems); got != n {
			t.Errorf("%d candidates offered, want %d", got, n)
		}
	}
}

func TestRulesOffAreTuned(t *testing.T) {
	if Tuned.Context || Tuned.ChatText || Tuned.QuoteIDFact || Tuned.Sticky != 0 || Tuned.NoAskSystem || Tuned.Shortlist != 12 ||
		Tuned.Unsure || Tuned.StickyUnsureWords != 0 || Tuned.OldAfter != 0 {
		t.Fatalf("a rule being measured is on in Tuned: %+v", Tuned)
	}
}
