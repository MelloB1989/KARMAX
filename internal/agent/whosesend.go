package agent

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/MelloB1989/karmax/internal/policy"
	"github.com/MelloB1989/karmax/internal/store"
	"go.uber.org/zap"
)

// Whose a send is, when several turns are at work.
//
// A send some turn has on record as its own (turn_sends) is that turn's. One
// that nobody recorded, as from the session's own shell, belongs to the turn that
// had taken the session last when it came: it says nothing of a turn itself, and
// whichever turn began it, that one is still to report. A turn may have let the
// session go long before it reports, so that it came late proves nothing.
//
// What a turn leaves to another is told by that other one, at the latest when it
// ends (over), when it is still at work after leftFor, or when the lanes stop:
// what is left is in memory only. A turn that has ended is left nothing.

// sessionHold is a turn that took the session, and what was on record as sent then.
type sessionHold struct {
	b      *turnBatch
	from   time.Time
	before map[string]bool
	over   time.Time // when its turn ended; zero while it is at work
	// left is what an earlier turn did not tell of because it is this one's.
	left []store.StoredChannelMessage
}

// leftFor is how long a send is left to a turn that has yet to end.
const leftFor = 2 * time.Second

// errLeftToAnother is a list of sends that leaves out one which another turn
// tells of, and which nothing proves was not this turn's.
var errLeftToAnother = errors.New("another turn tells of a send that nobody has on record as its own")

// errToldBefore is a list of sends that leaves out one the operator was told of.
var errToldBefore = errors.New("a send was told of before")

// tookSession notes that a turn has the session from now on. before is
// sentInSecond(from).
func (l *lanes) tookSession(b *turnBatch, from time.Time, before map[string]bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.holds = append(l.holds, &sessionHold{b: b, from: from.Truncate(time.Second), before: before})
}

// holdOf is the hold a send came in: the last one begun before it. It is nil
// when none had. It is not sure when the send came in the second that hold began
// and what was on record then could not be read. Held under mu.
func (l *lanes) holdOf(r store.StoredChannelMessage) (h *sessionHold, sure bool) {
	for _, h := range slices.Backward(l.holds) {
		if !h.before[r.ID] && !r.CreatedAt.Before(h.from) {
			return h, !h.before[olderUnread] || r.CreatedAt.Unix() > h.from.Unix()
		}
	}
	return nil, true
}

// cameToAnother reports whether a send nobody has on record is, by the session,
// another turn's than b's.
func (l *lanes) cameToAnother(b *turnBatch, r store.StoredChannelMessage) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	h, sure := l.holdOf(r)
	return h != nil && h.b != b && sure
}

// mayBeAnothers is cameToAnother for a caller that must not take another turn's
// send for b's: it is also true when nobody can say.
func (l *lanes) mayBeAnothers(b *turnBatch, r store.StoredChannelMessage) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	h, sure := l.holdOf(r)
	return !sure || h != nil && h.b != b
}

// leaveTo leaves a send nobody has on record to the turn it came to, which tells
// of it. It reports false when it is b's or may be, or that turn has ended.
func (l *lanes) leaveTo(b *turnBatch, r store.StoredChannelMessage) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	h, sure := l.holdOf(r)
	if h == nil || h.b == b || !sure || !h.over.IsZero() || l.closed || l.ctx.Err() != nil {
		return false
	}
	if h.left = append(h.left, r); len(h.left) == 1 {
		l.clock.AfterFunc(leftFor, func() { l.tellAllLeft(h) })
		context.AfterFunc(l.ctx, func() { l.tellAllLeft(h) })
	}
	return true
}

// endHolds notes that b has ended, and returns what was left to it. Holds that no
// turn at work can ask about any more are dropped. Held under mu, with b no
// longer at work.
func (l *lanes) endHolds(b *turnBatch) (left []store.StoredChannelMessage) {
	now := time.Now()
	for _, h := range l.holds {
		if h.b == b && h.over.IsZero() {
			h.over = now
			left, h.left = append(left, h.left...), nil
		}
	}
	l.holds = slices.DeleteFunc(l.holds, func(h *sessionHold) bool {
		if h.over.IsZero() {
			return false
		}
		for w := range l.atWork {
			if w.started.Before(h.over.Add(2 * time.Second)) { // the record is kept to the second
				return false
			}
		}
		return true
	})
	return left
}

// tellAllLeft tells of what was left to one turn, or with nil to any. One call at
// a time, so that a stop waits for what is being told.
func (l *lanes) tellAllLeft(only *sessionHold) {
	l.leftMu.Lock()
	defer l.leftMu.Unlock()
	l.mu.Lock()
	var left []store.StoredChannelMessage
	for _, h := range l.holds {
		if only == nil || h == only {
			left, h.left = append(left, h.left...), nil
		}
	}
	l.mu.Unlock()
	l.a.tellLeft(left)
}

// tellLeft tells of what was left to a turn and it did not name, as the turn of
// one of the operator's messages does not when it went well.
func (a *Agent) tellLeft(left []store.StoredChannelMessage) {
	if len(left) == 0 || !a.operatingPolicy().ToWhatsApp(policy.Sent) {
		return
	}
	if lines, _ := a.reportRows(left); len(lines) > 0 {
		a.sendReport("Sent as you:\n• " + strings.Join(lines, "\n• "))
	}
}

// sendKey is a send as both records have it.
func sendKey(chat, content string) string {
	return chat + "\x00" + truncateStr(content, laneSendLength)
}

// ownSends drops from rows what is shown to be another turn's. A record of a send
// stands for one row of the same chat and words. The error says that the list
// may lack some of the turn's own; the rows are good all the same.
func (a *Agent) ownSends(b *turnBatch, since time.Time, rows []store.StoredChannelMessage) ([]store.StoredChannelMessage, error) {
	l := a.laneSet()
	if b == nil || l == nil || len(rows) == 0 {
		return rows, nil
	}
	own, err := store.ReadTwice(func() ([]store.TurnSend, error) { return l.st.TurnSends(b.id) })
	others, oerr := store.ReadTwice(func() ([]store.TurnSend, error) {
		return l.st.OtherSends(b.id, since.Truncate(time.Second).Add(-time.Second))
	}) // recorded just before it is made
	if err = errors.Join(err, oerr); err != nil {
		a.log.Warn("could not read whose the sends on record are", zap.String("turn", b.id), zap.Error(err))
		return rows, err
	}
	ours, theirs := map[string]int{}, map[string]int{}
	for _, s := range own {
		if s.Status != store.SendFailed {
			ours[sendKey(s.Chat, s.Content)]++
		}
	}
	for _, s := range others {
		if s.BatchID != nobodysTurn { // a chat's or an ask's: no turn tells of it
			theirs[sendKey(s.Chat, s.Content)]++
		}
	}
	var out []store.StoredChannelMessage
	for _, r := range rows {
		k := sendKey(r.ChannelID, r.Content)
		switch {
		case theirs[k] > 0 && (ours[k] == 0 || l.cameToAnother(b, r)):
			theirs[k]--
		case ours[k] > 0:
			ours[k]--
			out = append(out, r)
		case l.leaveTo(b, r):
			err = errLeftToAnother
		default:
			out = append(out, r)
		}
	}
	return out, err
}
