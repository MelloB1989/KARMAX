package workroute

import (
	"context"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/sources"
)

// Label is what a person, or a blind judge, says of one event: which earlier
// events are the same piece of work (Same), and which may be (Maybe). Ids are
// those of the bus.
type Label struct{ Same, Maybe []string }

// Tally counts the labelled events. A join is Right when the item holds an
// event of Same, Maybe when it holds one of Maybe; Unknown joins are ones the
// label says nothing about, which may be right or wrong. Missed are events
// that continue an earlier one and were put on no item of theirs.
type Tally struct {
	Right, Maybe, Unknown, Missed int
	Continues                     int // labelled events that have a Same
	Facts                         int // joins that no model decided
}

func (t *Tally) add(l Label, holds func(ids []string) bool, joined, fact bool) {
	right := joined && holds(l.Same)
	switch {
	case right:
		t.Right++
	case joined && holds(l.Maybe):
		t.Maybe++
	case joined:
		t.Unknown++
	}
	if len(l.Same) > 0 {
		t.Continues++
		if !right {
			t.Missed++
		}
	}
	if joined && fact {
		t.Facts++
	}
}

// Cut is what the labelled events would have come to under other cuts, from
// the answers of this run. The items are still those of the run's own cuts, so
// it says where to look; a run with the new cuts is the proof.
type Cut struct {
	Join, JoinJustBefore float64
	Tally
}

// Measured is one run over a stretch of events.
type Measured struct {
	Events, Routed, Asked int
	Skipped               map[Skip]int // events that name no work, by reason
	Unrouted              int          // of them, those with a label
	Run                   Tally
	Cuts                  []Cut
	// The run's labelled events by channel (WhatsApp, Google Chat, Slack,
	// mail, webhook, other), by the rule that placed them ("new" when none
	// joined), and those whose related events are all in another chat.
	ByKind, ByRule map[string]*Tally
	Elsewhere      Tally
}

// Measure routes the events in order, as the daemon would have, and compares
// the labelled ones with their labels. at is told the time of each event
// first. Stop it by cancelling ctx: what it had by then is returned.
func (r *Router) Measure(ctx context.Context, events []bus.Event, labels map[string]Label, at func(time.Time)) (Measured, error) {
	type asked struct {
		label Label
		cands []candidate
		first answer
		on    []map[string]bool // what each candidate held then
	}
	m := Measured{Skipped: map[Skip]int{}, ByKind: map[string]*Tally{}, ByRule: map[string]*Tally{}}
	chatOf := map[string]string{} // bus id to chat
	var questions []asked
	held := map[string]map[string]bool{} // bus ids by item
	var label Label
	var known bool
	r.onAnswer = func(cands []candidate, first answer) {
		if !known {
			return
		}
		a := asked{label: label, cands: cands, first: first}
		for _, c := range cands {
			on := map[string]bool{}
			for id := range held[c.item] {
				on[id] = true
			}
			a.on = append(a.on, on)
		}
		questions = append(questions, a)
	}
	defer func() { r.onAnswer = nil }()

	var base Tally // the labelled events no model was asked about
	for _, e := range events {
		if ctx.Err() != nil {
			break
		}
		at(e.Timestamp)
		m.Events++
		ev, skip := FromBus(e)
		label, known = labels[e.ID]
		if skip != "" {
			m.Skipped[skip]++
			if known {
				m.Unrouted++
			}
			continue
		}
		before := len(questions)
		res, err := r.Route(ctx, ev)
		if err != nil {
			if ctx.Err() != nil {
				break
			}
			return m, fmt.Errorf("event %s: %w", e.ID, err)
		}
		m.Routed++
		m.Asked += res.Decision.Asked
		item := res.Placed.Item.ID
		if known && !res.Repeat {
			holds := func(ids []string) bool { return anyOf(held[item], ids) }
			fact := res.Decision.Asked == 0
			joined := !res.Placed.Created
			m.Run.add(label, holds, joined, fact)
			for _, t := range []*Tally{tallyOf(m.ByKind, KindOf(ev)), tallyOf(m.ByRule, ruleOf(res.Decision, joined))} {
				t.add(label, holds, joined, fact)
			}
			if len(label.Same) > 0 && !slices.ContainsFunc(label.Same, func(id string) bool { c, ok := chatOf[id]; return ok && c == ev.Chat() && c != "" }) {
				m.Elsewhere.add(label, holds, joined, fact)
			}
			if len(questions) == before {
				base.add(label, holds, !res.Placed.Created, fact)
			}
		}
		if held[item] == nil {
			held[item] = map[string]bool{}
		}
		held[item][e.ID] = true
		chatOf[e.ID] = ev.Chat()
	}

	try := func(join, just float64) {
		p := r.o.Policy
		p.Join, p.JoinJustBefore = join, just
		c := Cut{Join: join, JoinJustBefore: just, Tally: base}
		for _, q := range questions {
			v := p.settle(q.cands, q.first, func() []answer { return nil })
			c.add(q.label, func(ids []string) bool { return anyOf(q.on[v.join], ids) }, v.join >= 0, false)
		}
		m.Cuts = append(m.Cuts, c)
	}
	for j := 70; j <= 94; j += 2 {
		try(float64(j)/100, r.o.Policy.JoinJustBefore)
	}
	for j := 50; j <= 90; j += 5 {
		try(r.o.Policy.Join, float64(j)/100)
	}
	return m, ctx.Err()
}

func tallyOf(m map[string]*Tally, k string) *Tally {
	if m[k] == nil {
		m[k] = &Tally{}
	}
	return m[k]
}

// ruleOf names what placed an event: the reason a decision gives, else how.
func ruleOf(d Decision, joined bool) string {
	switch {
	case !joined:
		return "new"
	case d.Reason != "":
		return string(d.How) + ": " + d.Reason
	}
	return string(d.How)
}

// KindOf is the channel an event came by, as the figures group them.
func KindOf(ev Event) string {
	if ev.Object && strings.HasPrefix(ev.Where, "webhook") {
		return "webhook"
	}
	word, _, _ := strings.Cut(strings.ToLower(ev.Where), " ")
	switch word {
	case "whatsapp":
		return "WhatsApp"
	case "gchat", "googlechat", "google_chat":
		return "Google Chat"
	case "slack":
		return "Slack"
	case "gmail", "mail", "email", "outlook":
		return "mail"
	case "webhook":
		return "webhook"
	}
	return "other"
}

// Lacks names the fields an event lacks that a rule switched on in p depends
// on: whether the sender was verified, the text, the chat. A measurement
// that went on without them would measure a rule that never fired.
func Lacks(p Policy, e bus.Event) []string {
	var out []string
	// A chat message without its chat is not routed, or is read as a
	// system's object: the chat rules would never see it.
	src, isSrc := sources.FromBusEvent(e)
	chatty := e.Kind == bus.EventCommsMessage || isSrc && (src.Source == "gchat" || src.Source == "slack")
	if conv, ok := bus.ConversationOf(e); (p.Context || p.Sticky > 0 || p.QuoteIDFact) && chatty && (!ok || !conv.Valid()) {
		out = append(out, "chat id")
	}
	ev, skip := FromBus(e)
	if skip != "" || (ev.Object && !ev.comment) {
		return out
	}
	_, signed := e.Payload[bus.PayloadSenderVerified]
	if (p.Sticky > 0 || p.QuoteIDFact) && !signed && (e.Kind == bus.EventCommsMessage || e.Kind == bus.EventWebhookFired && !isSource(e)) {
		out = append(out, bus.PayloadSenderVerified)
	}
	if p.ChatText && ev.Chat() != "" {
		if src, ok := sources.FromBusEvent(e); ok {
			// Mail has no text field; Google Chat and Slack write one.
			if _, said := src.Data["text"]; !said && (src.Source == "gchat" || src.Source == "slack") {
				out = append(out, "text")
			}
		} else if _, said := e.Payload["content"]; !said && e.Kind == bus.EventCommsMessage {
			out = append(out, "text")
		}
	}
	return out
}

func isSource(e bus.Event) bool { _, ok := sources.FromBusEvent(e); return ok }

func anyOf(on map[string]bool, ids []string) bool {
	for _, id := range ids {
		if on[id] {
			return true
		}
	}
	return false
}

// Print writes the figures: counts only.
func (m Measured) Print(w io.Writer) {
	line := func(name string, t Tally) {
		joins := t.Right + t.Maybe + t.Unknown
		fmt.Fprintf(w, "%-22s joins %4d (%d by fact)  right %4d  maybe %3d  unlabelled %3d  missed %4d of %4d", name, joins, t.Facts, t.Right, t.Maybe, t.Unknown, t.Missed, t.Continues)
		if joins > 0 {
			fmt.Fprintf(w, "  right at least %.1f%%", 100*float64(t.Right)/float64(joins))
		}
		if t.Continues > 0 {
			fmt.Fprintf(w, "  found %.1f%%", 100*float64(t.Continues-t.Missed)/float64(t.Continues))
		}
		fmt.Fprintln(w)
	}
	fmt.Fprintf(w, "%d events, %d routed, %d questions answered\n", m.Events, m.Routed, m.Asked)
	for _, why := range slices.Sorted(maps.Keys(m.Skipped)) {
		fmt.Fprintf(w, "  not routed: %d, %s\n", m.Skipped[why], why)
	}
	if m.Unrouted > 0 {
		fmt.Fprintf(w, "  %d labelled events are among them and are not in the figures\n", m.Unrouted)
	}
	line("this run", m.Run)
	fmt.Fprintln(w, "\nBy channel:")
	for _, k := range slices.Sorted(maps.Keys(m.ByKind)) {
		line(k, *m.ByKind[k])
	}
	fmt.Fprintln(w, "\nBy the rule that placed them:")
	for _, k := range slices.Sorted(maps.Keys(m.ByRule)) {
		line(k, *m.ByRule[k])
	}
	fmt.Fprintln(w, "\nThe related message is only in another chat:")
	line("another chat", m.Elsewhere)
	fmt.Fprintln(w, "\nThe same answers under other cuts:")
	for _, c := range m.Cuts {
		line(fmt.Sprintf("join %.2f, after %.2f", c.Join, c.JoinJustBefore), c.Tally)
	}
}
