package agent

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/comms"
	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/pkg/karmahelper"
	"go.uber.org/zap"
)

// What a failed turn had done.
//
// A turn that sent or changed anything is not run again, whole or in part:
// doing it over is worse than leaving it. What it did is kept with its lane,
// and the next turn there starts with that in front of it.

// turnDid is what one failed turn had done, and what it was about.
type turnDid struct {
	At    time.Time        `json:"at"`
	About []string         `json:"about"`
	Sent  []store.TurnSend `json:"sent,omitempty"`
	Ran   []string         `json:"ran,omitempty"`
}

const (
	laneDidState = "did:" // and the lane
	laneDidKept  = 3      // failed turns remembered per lane
)

// whatItDid finds what a turn that failed had done since started. acted is also
// true when there is no telling: only a turn known to have done nothing may
// run again. older is what was on record as sent when it began.
func (l *lanes) whatItDid(b *turnBatch, started time.Time, older map[string]bool, cause error) (did *turnDid, acted bool) {
	var f *turnFailure
	if !errors.As(cause, &f) {
		return nil, true
	}
	did = &turnDid{At: started, Ran: describeCalls(f.calls, maxDoneLines)}
	for _, w := range b.events[:min(len(b.events), 10)] {
		did.About = append(did.About, truncateStr(eventHeadline(w.evt), 200))
	}
	recorded, err := l.st.TurnSends(b.id)
	if err != nil {
		return did, true
	}
	for _, s := range recorded {
		if s.Status != store.SendFailed && s.CreatedAt.UnixMilli() >= started.UnixMilli() {
			did.Sent = append(did.Sent, s)
		}
	}
	made := &turnBatch{id: b.id, sends: did.Sent}
	rows, err := l.sentDuring(b.id, started)
	if err != nil {
		return did, true
	}
	for _, r := range rows {
		if older[r.ID] {
			continue
		}
		if confirmed, _ := made.confirm(r); !confirmed {
			made.sends = append(made.sends, sendOf(r))
		}
	}
	did.Sent = made.sends
	return did, len(did.Sent) > 0 || !l.a.onlyRead(f.calls)
}

// onlyRead reports whether every call was to a tool whose manifest says it
// only reads. A tool that does not say so, or that cannot be found, acted.
func (a *Agent) onlyRead(calls []karmahelper.ToolCallRecord) bool {
	for _, c := range calls {
		found := a.lendNamed([]string{c.Name})
		if len(found) == 0 {
			return false
		}
		for _, t := range found {
			if !t.Manifest().ReadOnly {
				return false
			}
		}
	}
	return true
}

// sentDuring is what is on record as sent since a turn began, by any route, but
// for what other turns are on record as sending, and what is no agent's.
func (l *lanes) sentDuring(batchID string, started time.Time) ([]store.StoredChannelMessage, error) {
	rows, err := l.a.store.ListOutboundSince(started, 50)
	if err != nil {
		return nil, err
	}
	// The record is kept to the second, so it can show the answer of the turn
	// before, which went out as this one began, and it shows what turns beside
	// this one said. What other turns are on record as sending is theirs. A
	// turn records a send just before it makes it, hence the second of grace.
	others, err := l.st.OtherSends(batchID, started.Truncate(time.Second).Add(-time.Second))
	if err != nil {
		return nil, err
	}
	theirs := map[string]int{}
	for _, s := range others {
		theirs[s.Chat+"\x00"+s.Content]++
	}
	var out []store.StoredChannelMessage
	for _, r := range rows {
		if k := r.ChannelID + "\x00" + truncateStr(r.Content, laneSendLength); theirs[k] > 0 {
			theirs[k]--
			continue
		}
		if comms.IsAnswerProducer(r.SenderID) && !lateEcho(r, started) && strings.TrimSpace(r.Content) != ackMessage {
			out = append(out, r)
		}
	}
	return out, nil
}

func sendOf(r store.StoredChannelMessage) store.TurnSend {
	return store.TurnSend{ChannelID: strings.TrimSpace(channelLabel(r.ChannelType) + " " + r.SenderName),
		Chat: r.ChannelID, Content: truncateStr(r.Content, laneSendLength), Status: store.SendSent}
}

// remember keeps what a failed turn did for the next turn of its lanes.
func (l *lanes) remember(b *turnBatch, d *turnDid) {
	if d == nil {
		return
	}
	l.mu.Lock()
	for _, q := range b.lanes {
		kept := append(l.did[q.key][:len(l.did[q.key]):len(l.did[q.key])], d)
		l.did[q.key] = kept[max(0, len(kept)-laneDidKept):]
	}
	l.mu.Unlock()
	l.saveDid(b.lanes)
}

// remembered hands a turn that starts what its lanes remember. Held under mu.
func (l *lanes) remembered(b *turnBatch) {
	seen := map[*turnDid]bool{}
	b.before = nil
	for _, q := range b.lanes {
		for _, d := range l.did[q.key] {
			if !seen[d] {
				seen[d] = true
				b.before = append(b.before, d)
			}
		}
	}
}

// dealtWith forgets what a turn that worked had been told.
func (l *lanes) dealtWith(b *turnBatch) {
	if len(b.before) == 0 {
		return
	}
	told := map[*turnDid]bool{}
	for _, d := range b.before {
		told[d] = true
	}
	l.mu.Lock()
	for _, q := range b.lanes {
		var left []*turnDid
		for _, d := range l.did[q.key] {
			if !told[d] {
				left = append(left, d)
			}
		}
		if l.did[q.key] = left; len(left) == 0 {
			delete(l.did, q.key)
		}
	}
	l.mu.Unlock()
	l.saveDid(b.lanes)
}

func (l *lanes) saveDid(qs []*laneQueue) {
	for _, q := range qs {
		value := ""
		l.mu.Lock()
		if ds := l.did[q.key]; len(ds) > 0 {
			raw, _ := json.Marshal(ds)
			value = string(raw)
		}
		l.mu.Unlock()
		l.saveState(laneDidState+q.key, value)
	}
}

func (l *lanes) saveState(name, value string) {
	if err := l.st.SetLaneState(l.a.def.ID, name, value); err != nil {
		l.log.Warn("could not write down what lanes must remember; it is kept until a restart", zap.String("what", name), zap.Error(err))
	}
}

// readDid takes up what the last process remembered, but for what is too old
// to matter.
func readDid(state map[string]string, now time.Time) map[string][]*turnDid {
	out := map[string][]*turnDid{}
	for k, v := range state {
		lane, ok := strings.CutPrefix(k, laneDidState)
		if !ok {
			continue
		}
		var ds []*turnDid
		_ = json.Unmarshal([]byte(v), &ds)
		for _, d := range ds {
			if d != nil && now.Sub(d.At) < laneStale {
				out[lane] = append(out[lane], d)
			}
		}
	}
	return out
}

// beforeNote tells a turn what the failed turns before it had done.
func beforeNote(b *turnBatch) string {
	if b == nil || len(b.before) == 0 {
		return ""
	}
	var s strings.Builder
	for _, d := range b.before {
		fmt.Fprintf(&s, "## A turn here failed part-way, at %s\n\nIt was about:\n", d.At.Local().Format("15:04"))
		for _, h := range d.About {
			s.WriteString("- " + h + "\n")
		}
		if len(d.Sent) > 0 {
			listSends(&s, "Already sent by it. Do not send these again:", d.Sent, store.SendSent)
			listSends(&s, "May or may not have been sent. Look at the conversation first, and send one only if it is not there:", d.Sent, store.SendUnknown)
		}
		if len(d.Ran) > 0 {
			s.WriteString("\n\nAlready done by it:\n- " + strings.Join(d.Ran, "\n- ") + "\n")
		}
		s.WriteString("\nIt was not run again, and whoever asked was told it failed. Something else may have been done without a record: " +
			"check before you repeat an action, and do what it left undone only if you are asked for it below.\n\n")
	}
	return s.String()
}

// laneLeftNamed bounds the unanswered messages a notice names one by one.
const laneLeftNamed = 5

// tellActed tells the operator about a turn over several messages that did
// something and then failed. Its messages are closed and not run again on
// their own, so the notice says what went out and names each message left
// unanswered: the operator can say "do it" for them.
func (l *lanes) tellActed(in turnInput, lead bus.Event, started time.Time, did *turnDid, cause error) {
	a := l.a
	if a.ctx != nil && a.ctx.Err() != nil {
		return // shutting down
	}
	text := actedNotice(rootCause(cause), a.doneDuring(started, cause, in.older), in.unsure, len(in.events), a.unanswered(in.events, did))
	to := lead
	for _, e := range in.events {
		if !a.isOperatorMessage(to) && a.isOperatorMessage(e) {
			to = e
		}
	}
	channelID, _ := to.Payload["karmax_channel_id"].(string)
	if target := chatOf(to); a.isOperatorMessage(to) && channelID != "" && a.commsSend != nil {
		if err := a.sendStatus(channelID, target, text); err == nil {
			return
		} else {
			a.log.Warn("could not tell the operator a turn failed; sending it as a report", zap.Error(err))
		}
	}
	a.sendReport(text)
}

// unanswered is each message of a turn that cannot be shown to have had its
// answer: who it was from and its first words. Only the one message of its
// chat in the turn, when something on record went to that chat, had one; of
// several in a chat, one reply cannot be told to answer each. Without a
// record, all of them.
func (a *Agent) unanswered(evs []bus.Event, did *turnDid) []string {
	answered, many := map[string]bool{}, map[string]int{}
	if did != nil {
		for _, s := range did.Sent {
			if s.Status == store.SendSent {
				answered[s.Chat] = true
			}
		}
	}
	own := func(e bus.Event) bool {
		k := revisionOf(e).Kind
		return k != comms.RevisionEdited && k != comms.RevisionDeleted // not an edit or a deletion of another
	}
	for _, e := range evs {
		if own(e) {
			many[chatOf(e)]++
		}
	}
	var out []string
	for _, e := range evs {
		if !own(e) {
			continue
		}
		if chat := chatOf(e); chat != "" && answered[chat] && many[chat] == 1 {
			continue
		}
		words, _ := e.Payload["content"].(string)
		if e.Kind != bus.EventCommsMessage || strings.TrimSpace(words) == "" {
			words = eventHeadline(e)
		}
		out = append(out, fmt.Sprintf("%s: “%s”", a.fromWhere(e), firstWords(words, 8)))
	}
	return out
}

// firstWords is the start of a message, cut at n words or 60 characters.
func firstWords(s string, n int) string {
	f := strings.Fields(s)
	cut := len(f) > n
	if cut {
		f = f[:n]
	}
	out := strings.Join(f, " ")
	if r := []rune(out); len(r) > 60 {
		out, cut = string(r[:60]), true
	}
	if cut {
		out += "…"
	}
	return out
}

// actedNotice is what the operator hears of a turn over several messages that
// acted and then failed.
func actedNotice(why string, done []string, unsure bool, messages int, left []string) string {
	if why == "" {
		why = "something failed on my side"
	}
	var b strings.Builder
	fmt.Fprintf(&b, "I couldn't finish those %d messages: %s.\n", messages, why)
	switch {
	case len(done) > 0:
		b.WriteString("Already done before it stopped:\n")
		for _, d := range done {
			b.WriteString("• " + d + "\n")
		}
	case unsure:
		b.WriteString("I can't tell whether any of it was done, so look before asking again.\n")
	default:
		b.WriteString("Nothing is on record as sent, but a tool was used that may have changed something.\n")
	}
	if len(left) == 0 {
		b.WriteString("Every one of them had an answer. Don't send them again — that would do these twice.")
		return b.String()
	}
	b.WriteString("Not answered, and not tried again on their own:\n")
	for _, s := range left[:min(len(left), laneLeftNamed)] {
		b.WriteString("• " + s + "\n")
	}
	if n := len(left) - laneLeftNamed; n > 0 {
		fmt.Fprintf(&b, "and %d more\n", n)
	}
	b.WriteString("Say \"do it\" and I'll handle these, without repeating what already went out.")
	return b.String()
}
