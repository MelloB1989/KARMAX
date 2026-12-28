package agent

import (
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/MelloB1989/karmax/internal/comms"
	"github.com/MelloB1989/karmax/internal/store"
	"go.uber.org/zap"
)

// Whose a send is without lanes, where each chat's turns run beside the others'.
//
// The ledger of sends has the turn that made one (comms.SendRecord.Turn). What
// it has under another turn is that turn's. What it has under no turn, as from a
// session's shell, may be anyone's. What it has not at all, as everything while
// sends are not written down, is told by who was at work when it came: the turn's
// own when it was alone. Beside another turn nothing says whose it is. It is then
// no reason to give up a turn that shows no other sign of having acted, or every
// send in one chat would end the turns of all others; but a turn that is told of
// as cut or failed names it as in doubt, and not as done.

type whoseSend int

const (
	itsOwn       whoseSend = iota
	anotherTurns           // the ledger has it under another turn
	nobodySays             // the ledger has it under no turn, or cannot be read
	eitherOnes             // not in the ledger, and another turn was at work
)

// workSpan is from when to when a turn could send: from its model being asked to
// its end. Turns keep each other's spans and not each other, or a chain of
// overlapping ones would never be let go.
type workSpan struct {
	mu       sync.Mutex
	from, to time.Time
}

func (s *workSpan) begin() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.from.IsZero() {
		s.from = time.Now()
	}
}

func (s *workSpan) end() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.to = time.Now()
}

func (s *workSpan) times() (from, to time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.from, s.to
}

// covers reports whether a send on record at that time, which is kept to the
// second, may have come within the span.
func (s *workSpan) covers(at time.Time) bool {
	from, to := s.times()
	return !from.IsZero() && !at.Before(from.Truncate(time.Second)) && (to.IsZero() || !at.After(to))
}

func (w *turnWork) besideOf(s *workSpan) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.beside = append(w.beside, s)
}

func (w *turnWork) besideAnother(at time.Time) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return slices.ContainsFunc(w.beside, func(s *workSpan) bool { return s.covers(at) })
}

// ledgerReach is how long before a send is on record as made the ledger may have
// it: it is written down first, and a slow provider may take that long.
const ledgerReach = 15 * time.Minute

// whoseSends says of each row whose it is, as seen from w's turn.
func (a *Agent) whoseSends(w *turnWork, rows []store.StoredChannelMessage) []whoseSend {
	if len(rows) == 0 {
		return nil
	}
	ledger, err := store.ReadTwice(func() ([]comms.SendRecord, error) { return comms.Sends(a.store) })
	if err != nil {
		a.log.Warn("could not read whose the sends beside a turn are", zap.String("event", w.evt.ID), zap.Error(err))
	}
	key := func(chat, text string) string { return chat + "\x00" + strings.TrimSpace(text) }
	alike := map[string]int{}
	for _, r := range rows {
		alike[key(r.ChannelID, r.Content)]++
	}
	out := make([]whoseSend, len(rows))
	for i, r := range rows {
		k, found := key(r.ChannelID, r.Content), false
		for _, s := range ledger {
			if key(s.Target, s.Text) != k || s.At.Before(r.CreatedAt.Add(-ledgerReach)) || s.At.After(r.CreatedAt.Add(time.Second)) {
				continue
			}
			whose := anotherTurns
			switch {
			case s.Turn == "" || s.Repeat != "" || alike[k] > 1: // one entry stands for all sends of the same words
				whose = nobodySays
			case s.Turn == w.evt.ID:
				whose = itsOwn
			}
			if found && out[i] != whose {
				whose = nobodySays
			}
			out[i], found = whose, true
		}
		switch {
		case found:
		case err != nil:
			out[i] = nobodySays
		case w.besideAnother(r.CreatedAt):
			out[i] = eitherOnes
		}
	}
	return out
}

// sentBy is what a turn that failed or was cut sent, once each, in the words of
// a report. Without lanes that is only what is shown to be its own.
func (a *Agent) sentBy(in turnInput, since time.Time) ([]string, error) {
	if in.work == nil || in.batch != nil || a.store == nil {
		sent, _, err := a.listSentBy(in, since)
		return sent, err
	}
	own, _, err := a.splitSends(in, since)
	if err != nil {
		return nil, err
	}
	out, _ := a.reportRows(own)
	if len(out) < len(own) {
		err = errToldBefore
	}
	return out, err
}

// maybeDone is what went out while a turn without lanes was at work and nothing
// shows whose it is. It is not marked as told: whoever sent it still tells of it.
func (a *Agent) maybeDone(in turnInput, since time.Time) (out []string) {
	if in.work == nil || in.batch != nil || a.store == nil {
		return nil
	}
	_, maybe, _ := a.splitSends(in, since) // sentBy says when it cannot be read
	for _, r := range maybe {
		out = append(out, a.sendLine(r))
	}
	return out
}

// splitSends lists what a turn without lanes sent, and what it may have sent. For
// one that was cut that includes what went to the operator's chats, but for its
// own, which is asked about apart.
func (a *Agent) splitSends(in turnInput, since time.Time) (own, maybe []store.StoredChannelMessage, err error) {
	rows, err := store.ReadTwice(func() ([]store.StoredChannelMessage, error) { return a.store.ListOutboundSince(since, 50) })
	if err != nil {
		a.log.Warn("could not list what this turn sent", zap.Error(err))
		return nil, nil, fmt.Errorf("%w: %w", errSentUnread, err)
	}
	rows = slices.DeleteFunc(rows, func(r store.StoredChannelMessage) bool {
		return in.older[r.ID] || !a.reportable(r) && !(in.work.cut() && agentsSend(r) && r.ChannelID != chatOf(in.work.evt))
	})
	for i, whose := range a.whoseSends(in.work, rows) {
		switch whose {
		case itsOwn:
			own = append(own, rows[i])
		case nobodySays, eitherOnes:
			maybe = append(maybe, rows[i])
		}
	}
	return own, maybe, nil
}

// maybeNotice stands after a notice of a failed turn (turnFailedNotice).
func maybeNotice(maybe []string) string {
	if len(maybe) == 0 {
		return ""
	}
	return "\nThis went out meanwhile, and I can't tell whether it was part of that:\n• " + strings.Join(maybe, "\n• ")
}
