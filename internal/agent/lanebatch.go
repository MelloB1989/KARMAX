package agent

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/comms"
	"github.com/MelloB1989/karmax/internal/memory"
	"github.com/MelloB1989/karmax/internal/policy"
	"github.com/MelloB1989/karmax/internal/sources"
	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/internal/tools"
)

// What one turn over several events is shown, and what is said after it.

const (
	// batchInFull is how many events a turn is shown in full; the rest are
	// one line each.
	batchInFull = 20
	// batchLineRunes bounds one of those lines: a person's message fits, a
	// pasted document does not.
	batchLineRunes = 2000
)

// turnInput is what one turn works on: one event, or a lane's batch.
type turnInput struct {
	events []bus.Event
	// other: it is another person's or a group's (handleTurn).
	other bool
	// batch is the lane turn this is; nil without lanes.
	batch *turnBatch
	// set is the run it is in; the zero one is the agent's now.
	set runSet
	// unsure: it failed, and there is no telling whether it had done anything.
	unsure bool
	// older is what was on record as sent when the turn began (sentInSecond).
	older map[string]bool
	// did is what the lanes found it had done before it failed (whatItDid).
	did *turnDid
	// done is what the caller has listed already (doneBy), which marks it as told.
	done []string
	// told: the operator is told of its failure by the lanes, and not again.
	told bool
	// acted: a lane turn that did something before it failed.
	acted bool
	// outlived: a turn whose run ended before it failed; it is told all the same.
	outlived bool
	// work is what is known of a turn without lanes while it is at work.
	work *turnWork
	// idle: it ended well and is known to have run no tool, so it sent nothing.
	idle bool
}

// lead is the event a turn answers and is named after. One event is its own.
// Of several it is the newest still standing, saying everything they say, and
// carrying the most serious verdict any of them was given.
func (in turnInput) lead() bus.Event {
	if len(in.events) == 1 {
		return in.events[0]
	}
	views := viewsOf(in.events)
	at := len(in.events) - 1
	for i := at; i >= 0; i-- {
		if views[i].live() {
			at = i
			break
		}
	}
	lead := in.events[at]
	p := make(map[string]any, len(lead.Payload))
	for k, v := range lead.Payload {
		p[k] = v
	}
	if lead.Kind == bus.EventCommsMessage {
		p["content"] = strings.Join(wordsOf(in.events, views), "\n")
	}
	lead.Meta = mergedVerdict(lead, in.events)
	if lead.Kind == bus.EventCommsMessage {
		lead.Meta[bus.MetaOwnWords] = views[at].text(lead)
	}
	lead.Payload = p
	return lead
}

// wordsOf is what the messages still standing say, in order.
func wordsOf(events []bus.Event, views []eventView) []string {
	var out []string
	for i, e := range events {
		if !views[i].live() {
			continue
		}
		if s := strings.TrimSpace(views[i].text(e)); s != "" {
			out = append(out, s)
		}
	}
	return out
}

// mergedVerdict is the screener's verdict on a batch: the most serious of
// each part.
func mergedVerdict(lead bus.Event, events []bus.Event) map[string]string {
	meta := make(map[string]string, len(lead.Meta))
	for k, v := range lead.Meta {
		meta[k] = v
	}
	worst := func(key string, order ...string) {
		best := -1
		for _, e := range events {
			for i, v := range order {
				if e.Meta[key] == v && i > best {
					best = i
				}
			}
		}
		if best >= 0 {
			meta[key] = order[best]
		}
	}
	highest := func(key string) {
		top, found := 0.0, false
		for _, e := range events {
			if f, err := strconv.ParseFloat(e.Meta[key], 64); err == nil && (!found || f > top) {
				top, found = f, true
			}
		}
		if found {
			meta[key] = strconv.FormatFloat(top, 'f', 2, 64)
		}
	}
	worst(bus.MetaReflexAction, "handle", "delegate", "escalate")
	worst(bus.MetaReflexEffort, effortTrivial, "normal", effortHeavy)
	worst(bus.MetaReflexApproval, "required")
	highest(bus.MetaReflexUrgency)
	highest(bus.MetaReflexRisk)
	// One event nobody screened, or could not, is enough to need the full engine.
	for _, e := range events {
		if e.Meta[bus.MetaReflexEffort] == "" && meta[bus.MetaReflexEffort] == effortTrivial {
			delete(meta, bus.MetaReflexEffort)
		}
	}
	return meta
}

// eventView is how later events in a batch changed one of its events.
type eventView struct {
	rev comms.Revision
	// of is the event in this batch a revision changes, or -1.
	of int
	// now is the latest text of a message edited later in the batch.
	now     string
	edited  bool
	deleted bool
}

// live reports an event that still says something of its own.
func (v eventView) live() bool {
	if v.deleted || v.rev.Kind == comms.RevisionDeleted {
		return false
	}
	return v.rev.Kind != comms.RevisionEdited || v.of < 0
}

func (v eventView) text(e bus.Event) string {
	if v.edited {
		return v.now
	}
	s, _ := e.Payload["content"].(string)
	if s == "" {
		s, _ = e.Payload["summary"].(string)
	}
	return s
}

// viewsOf applies the edits and deletions in a batch to what they change.
func viewsOf(events []bus.Event) []eventView {
	views := make([]eventView, len(events))
	byID := map[string]int{}
	for i, e := range events {
		v := eventView{rev: revisionOf(e), of: -1}
		if v.rev.Kind == comms.RevisionNew {
			if id := messageID(e); id != "" {
				byID[inChat(e, id)] = i
			}
		} else if v.rev.Kind == comms.RevisionDeleted && v.rev.Of != "" && v.rev.Of == messageID(e) {
			v.deleted = true // deleted while it waited: see standing
		} else if at, ok := byID[inChat(e, v.rev.Of)]; ok && v.rev.Of != "" {
			v.of = at
			switch v.rev.Kind {
			case comms.RevisionEdited:
				views[at].edited, views[at].now = true, v.text(e)
			case comms.RevisionDeleted:
				views[at].deleted = true
			}
		}
		views[i] = v
	}
	return views
}

// nothingLeft reports a batch whose every message was deleted before anybody
// read it.
func nothingLeft(events []bus.Event) bool {
	undone := false
	for _, v := range viewsOf(events) {
		if v.live() || (!v.deleted && v.of < 0 && v.rev.Kind != comms.RevisionNew) {
			return false
		}
		undone = undone || v.deleted
	}
	return undone
}

const taskHeading = "## Current Task\n\n"

// batchPrompt is the task of a turn over several events: every one, in the
// order it came, none left out. The rules that close each event's own prompt
// are said once when they are the same for all.
func batchPrompt(events []bus.Event, recentMem []memory.MemoryEntry) string {
	prompt, _ := batchPlaces(events, recentMem)
	return prompt
}

// batchPlaces is batchPrompt with where each message stands in it. An edit or
// a deletion has no place: what it says is another message's.
func batchPlaces(events []bus.Event, recentMem []memory.MemoryEntry) (string, []store.Place) {
	var places []store.Place
	place := func(i, from, to int, v eventView) {
		if v.rev.Kind == comms.RevisionNew || v.rev.Kind == "" {
			places = append(places, store.Place{Event: events[i].ID, At: from, Len: to - from})
		}
	}
	views := viewsOf(events)
	full := min(len(events), batchInFull)
	bodies := make([]string, full)
	for i := range full {
		bodies[i] = eventBody(events[i], views[i])
	}
	bodies, rules := sharedRules(bodies)

	var b strings.Builder
	b.WriteString(strings.TrimSuffix(buildPromptFromEvent(events[0], recentMem), buildPromptFromEvent(events[0], nil)))
	b.WriteString(taskHeading)
	fmt.Fprintf(&b, "%d things arrived before you could start. All of them are below, oldest first; none was left out. "+
		"Read every one before you act, then deal with them together: messages from one conversation get one answer "+
		"that covers them all, not one each, and separate matters stay separate.\n\n", len(events))
	for i, body := range bodies {
		fmt.Fprintf(&b, "### %d of %d%s\n\n", i+1, len(events), arrived(events[i]))
		from := b.Len()
		b.WriteString(strings.TrimSpace(body))
		place(i, from, b.Len(), views[i])
		b.WriteString("\n\n")
	}
	if full < len(events) {
		fmt.Fprintf(&b, "### %d to %d of %d, one line each\n\n", full+1, len(events), len(events))
		for i := full; i < len(events); i++ {
			fmt.Fprintf(&b, "%d.%s ", i+1, arrived(events[i]))
			from := b.Len()
			b.WriteString(eventLine(events[i], views[i]))
			place(i, from, b.Len(), views[i])
			b.WriteString("\n")
		}
		b.WriteString("\n")
	}
	if rules != "" {
		b.WriteString("For each of these:\n" + rules + "\n")
	}
	return b.String(), places
}

func arrived(e bus.Event) string {
	if e.Timestamp.IsZero() {
		return ""
	}
	return " · " + e.Timestamp.Local().Format("Mon 15:04:05")
}

// eventBody is one event as its own turn would have been given it, as it
// stands now.
func eventBody(e bus.Event, v eventView) string {
	if s := revisionLine(v); s != "" {
		return s
	}
	note := ""
	if v.edited {
		p := make(map[string]any, len(e.Payload))
		for k, val := range e.Payload {
			p[k] = val
		}
		if _, chat := p["content"]; chat {
			p["content"] = v.now
		} else {
			p["summary"] = v.now
		}
		e.Payload = p
		note = "Edited by its sender since; this is how it reads now.\n"
	}
	if v.rev.Kind == comms.RevisionEdited {
		note = "This replaces what an earlier message said.\n"
	}
	return note + strings.TrimPrefix(buildPromptFromEvent(e, nil), taskHeading)
}

// revisionLine is all there is to say of an event that says nothing itself.
func revisionLine(v eventView) string {
	switch {
	case v.deleted:
		return "Its sender deleted this message before you read it. Do not act on it, and do not bring it up."
	case v.rev.Kind == comms.RevisionDeleted && v.of >= 0:
		return fmt.Sprintf("The sender deleted message %d.", v.of+1)
	case v.rev.Kind == comms.RevisionDeleted:
		return "The sender deleted a message from earlier in this conversation. If something you were doing rests on it, stop."
	case v.rev.Kind == comms.RevisionEdited && v.of >= 0:
		return fmt.Sprintf("The sender edited message %d; it is shown as it reads now.", v.of+1)
	}
	return ""
}

// eventLine is an event in one line. What a person wrote is kept whole, up to
// batchLineRunes.
func eventLine(e bus.Event, v eventView) string {
	if s := revisionLine(v); s != "" {
		return s
	}
	if e.Kind != bus.EventCommsMessage {
		if _, talk := bus.ConversationOf(e); !talk {
			return eventHeadline(e)
		}
	}
	who, _ := e.Payload["sender_name"].(string)
	if who == "" {
		who, _ = e.Payload["title"].(string)
	}
	words := []rune(strings.Join(strings.Fields(v.text(e)), " "))
	line := string(words)
	if len(words) > batchLineRunes {
		line = fmt.Sprintf("%s … (%d more characters: read the conversation)", string(words[:batchLineRunes]), len(words)-batchLineRunes)
	}
	if who != "" {
		line = who + ": " + line
	}
	return line
}

// sharedRules takes the closing list off every body when all of them end with
// the same one.
func sharedRules(bodies []string) ([]string, string) {
	rules := ""
	cut := make([]int, len(bodies))
	n := 0
	for i, body := range bodies {
		at := rulesStart(body)
		if at < 0 {
			continue // an event with nothing to do
		}
		if r := body[at:]; n == 0 {
			rules = r
		} else if r != rules {
			return bodies, ""
		}
		cut[i] = at
		n++
	}
	if n < 2 {
		return bodies, ""
	}
	out := make([]string, len(bodies))
	for i, body := range bodies {
		out[i] = body
		if rulesStart(body) >= 0 {
			out[i] = body[:cut[i]]
		}
	}
	return out, rules
}

// rulesStart is where the list that ends a prompt begins, or -1.
func rulesStart(body string) int {
	body = strings.TrimRight(body, "\n")
	at := -1
	for end := len(body); end > 0; {
		start := strings.LastIndexByte(body[:end], '\n') + 1
		if !strings.HasPrefix(body[start:end], "- ") {
			break
		}
		at, end = start, start-1
	}
	return at
}

// redeliveredNote tells a turn that runs again after a crash what the first
// run sent, or may have.
func redeliveredNote(b *turnBatch) string {
	if b == nil || !b.again {
		return ""
	}
	var s strings.Builder
	s.WriteString("\n## KARMAX stopped while this was being handled\n\nIt is being handled again from the start.")
	sent := listSends(&s, "Already sent since it began. Do not send these again:", b.sends, store.SendSent)
	unknown := listSends(&s, "May or may not have been sent. Look at the conversation first, and send one only if it is not there:", b.sends, store.SendUnknown)
	if !sent && !unknown {
		s.WriteString(" Nothing is on record as sent.")
	}
	// A shell command, or a tool that records only what succeeded, leaves no mark.
	s.WriteString("\nSomething else may have been done without a record: check before you repeat an action.\n")
	return s.String()
}

// listSends lists the sends of one status under a title, and reports whether
// there were any.
func listSends(s *strings.Builder, title string, sends []store.TurnSend, status string) bool {
	found := false
	for _, t := range sends {
		if t.Status != status {
			continue
		}
		if !found {
			s.WriteString("\n\n" + title + "\n")
			found = true
		}
		to := t.Chat
		if t.Thread != "" {
			to += " (thread " + t.Thread + ")"
		}
		fmt.Fprintf(s, "- %s to %s: %q\n", orDefault(t.ChannelID, "a message"), orDefault(to, "someone"), truncateStr(t.Content, 300))
	}
	return found
}

// promptSize is how many runes an event adds to a prompt shown it in full.
func promptSize(e bus.Event) int {
	body := eventBody(e, eventView{rev: revisionOf(e), of: -1})
	if at := rulesStart(body); at >= 0 {
		body = body[:at]
	}
	return utf8.RuneCountInString(body)
}

// lentToolsAll is every tool lent for any event in a turn, once each. The
// turn's own event is asked for first: it carries the words of all of them.
func (a *Agent) lentToolsAll(lead bus.Event, events []bus.Event) []tools.Tool {
	if len(events) == 1 {
		return a.lentTools(events[0])
	}
	var out []tools.Tool
	seen := map[string]bool{}
	for i, e := range append([]bus.Event{lead}, events...) {
		if i > 0 && e.ID == lead.ID {
			continue
		}
		for _, t := range a.lentTools(e) {
			if n := t.Manifest().Name; !seen[n] {
				seen[n] = true
				out = append(out, t)
			}
		}
	}
	return out
}

// deliverReport tells the operator about a turn, as deliverTurnReport does;
// over several events it is one message, with a line for each that pages.
func (a *Agent) deliverReport(in turnInput, lead bus.Event, since time.Time, response string) {
	if len(in.events) == 1 {
		a.sendReport(a.reportOf(in, lead, since, response, urgentHeader))
		return
	}
	if lead.Kind == bus.EventCommsMessage && a.FromOperator(lead) {
		return // as turnReport: they read the answer itself
	}
	p := a.operatingPolicy()
	var sent []string
	var unread bool
	if p.ToWhatsApp(policy.Sent) {
		recorded, dests, err := a.listSentBy(in, since)
		unread = errors.Is(err, errSentUnread)
		sent = append(recorded, newDeclarations(declaredSends(response), dests)...)
	}
	var heads []string
	var pages []unsentPage
	if p.ToWhatsApp(policy.Urgent) {
		for _, e := range in.events {
			now, page := a.pagesNow(e, response, urgentHeader, len(sent) > 0)
			if !now {
				continue
			}
			heads = append(heads, eventHeadline(e))
			if page != nil {
				pages = append(pages, *page)
			}
		}
	}
	var b strings.Builder
	switch len(heads) {
	case 0:
	case 1:
		b.WriteString(urgentHeader + heads[0] + "\n")
	default:
		fmt.Fprintf(&b, "%s%d at once:\n", urgentHeader, len(heads))
		for i, h := range heads {
			if i == batchInFull {
				fmt.Fprintf(&b, "• and %d more\n", len(heads)-i)
				break
			}
			b.WriteString("• " + h + "\n")
		}
	}
	if len(heads) > 0 {
		if done := strings.TrimSpace(withoutSentLines(response)); done != "" {
			b.WriteString(truncateStr(done, 700) + "\n")
		}
	}
	if len(sent) > 0 {
		if b.Len() > 0 {
			b.WriteString("\n")
		}
		b.WriteString("Sent as you:\n")
		for _, s := range sent {
			b.WriteString("• " + s + "\n")
		}
	}
	if unread && !in.idle {
		b.WriteString("\n" + sentUnreadLine)
	}
	text := strings.TrimSpace(b.String())
	for _, page := range pages {
		a.expectPage(text, page)
	}
	a.sendReport(text)
}

// noteAccounts records the account each source event arrived on.
func (a *Agent) noteAccounts(events []bus.Event) {
	for _, e := range events {
		if src, ok := sources.FromBusEvent(e); ok {
			a.noteSourceAccount(src, time.Now())
		}
	}
}
