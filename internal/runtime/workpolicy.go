package runtime

import (
	"github.com/MelloB1989/karmax/internal/switches"
	"github.com/MelloB1989/karmax/internal/workroute"
)

// workPolicy is routing's policy: Tuned, with the rules being measured turned
// on one by one. Read only when KARMAX_WORK is set. With none of these set it
// is Tuned with NoAskSystem on: a system's event joins only by a fact, and
// asking about it cost most of the tokens. What cannot be read is left as
// that default, and said.
//
//	KARMAX_WORK_CONTEXT=on         the question shows the chat's previous messages
//	KARMAX_WORK_CHAT_TEXT=on       a chat message's words are found where its text field lacks them
//	KARMAX_WORK_QUOTE_FACT=on      a reply naming a message of an item joins it as a fact
//	KARMAX_WORK_STICKY=30m         a message goes to the item last on in its chat that recently (0: off)
//	KARMAX_WORK_NO_ASK_SYSTEM=off  system events are asked about again (on by default)
//	KARMAX_WORK_CANDIDATES=12      how many items the question offers
//	KARMAX_WORK_UNSURE=on          "not new, not sure which" is kept on the likeliest item of the chat for its
//	                               owner to settle, and a long sticky join sharing no rare word is unsure too;
//	                               without KARMAX_WORK_CLAIMS nobody is told, so it only records
//	KARMAX_WORK_OLD=on             one place of the shortlist is kept for an old matter the message names
func workPolicy(get func(string) string) (p workroute.Policy, unread []string) {
	p = workroute.Tuned
	p.NoAskSystem = true
	env := switches.Env(get)
	for _, n := range []string{"KARMAX_WORK_CONTEXT", "KARMAX_WORK_CHAT_TEXT", "KARMAX_WORK_QUOTE_FACT", "KARMAX_WORK_NO_ASK_SYSTEM",
		"KARMAX_WORK_UNSURE", "KARMAX_WORK_OLD", "KARMAX_WORK_STICKY", "KARMAX_WORK_CANDIDATES"} {
		if !env.Known(n) {
			unread = append(unread, n)
		}
	}
	p.Context, p.ChatText, p.QuoteIDFact = env.On("KARMAX_WORK_CONTEXT"), env.On("KARMAX_WORK_CHAT_TEXT"), env.On("KARMAX_WORK_QUOTE_FACT")
	p.NoAskSystem = env.On("KARMAX_WORK_NO_ASK_SYSTEM")
	if env.On("KARMAX_WORK_UNSURE") {
		p.Unsure, p.UnsureNew, p.UnsureWithin, p.StickyUnsureWords = true, workroute.UnsureNew, workroute.UnsureWithin, workroute.StickyUnsureWords
	}
	if env.On("KARMAX_WORK_OLD") {
		p.OldAfter = workroute.OldAfter
	}
	p.Sticky = env.Duration("KARMAX_WORK_STICKY")
	p.Shortlist = env.Number("KARMAX_WORK_CANDIDATES")
	return p, unread
}

// workIdle are the switches that are set and do nothing, each with why.
func workIdle(p workroute.Policy, claims bool) (idle []string) {
	if (p.Unsure || p.StickyUnsureWords > 0) && !claims {
		idle = append(idle, "KARMAX_WORK_UNSURE: without KARMAX_WORK_CLAIMS no owner is told of an unsure message, so it is only recorded")
	}
	if p.StickyUnsureWords > 0 && p.Sticky <= 0 {
		idle = append(idle, "KARMAX_WORK_UNSURE: its sticky part needs KARMAX_WORK_STICKY")
	}
	return idle
}
