package agent

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/MelloB1989/karmax/internal/comms"
	"github.com/MelloB1989/karmax/internal/store"
	"go.uber.org/zap"
)

// Whose a send is without lanes, where each chat's turns run beside the others',
// beside other agents' turns and beside the rounds of tasks.
//
// The ledger of sends has the turn that made one (comms.SendRecord.Turn). What
// it has under another turn is that turn's. What it has under no turn, as from a
// session's shell or a task's round, or not at all, as everything while sends are
// not written down, is told by who was at work when it came: it counts as the
// turn's own when nobody else was. Beside another nothing says whose it is. It is
// then no reason to give up a turn that shows no other sign of having acted, or
// every send in one chat would end the turns of all others; but a turn that is
// told of as cut or failed names it as in doubt, and not as done.

type whoseSend int

const (
	itsOwn       whoseSend = iota
	anotherTurns           // the ledger has it under another turn
	nobodySays             // the ledger has it under no turn, or cannot be read: it counts, in doubt
	eitherOnes             // the ledger does not say, and something else was at work
)

// workSpan is from when to when a turn, or a task's round, could send: from its
// model being asked to its end. Turns keep each other's spans and not each other, or a chain of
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
	if s.to.IsZero() {
		s.to = time.Now()
	}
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

// workHere is who is at work in this process, whichever agent's turn or task's
// round it is, for each store: what was sent is read for all of them at once.
var workHere struct {
	mu sync.Mutex
	at map[*workSpan]workAt
}

type workAt struct {
	st   *store.Store
	turn *turnWork // nil for a task's round and a session
}

// joinWork lists work as at work until the returned func is called, and tells
// the turns at work and w, when it is a turn's, of each other.
func joinWork(st *store.Store, s *workSpan, w *turnWork) func() {
	workHere.mu.Lock()
	defer workHere.mu.Unlock()
	if workHere.at == nil {
		workHere.at = map[*workSpan]workAt{}
	}
	for span, other := range workHere.at {
		if other.st != st {
			continue
		}
		if other.turn != nil {
			other.turn.besideOf(s)
		}
		if w != nil {
			w.besideOf(span)
		}
	}
	workHere.at[s] = workAt{st, w}
	return func() {
		s.end()
		workHere.mu.Lock()
		defer workHere.mu.Unlock()
		delete(workHere.at, s)
	}
}

// TaskRoundAtWork lists a task's round as at work beside the turns. began is
// called when its session is given the round: until then it sends nothing. ended
// is called when the session is done with it, and may be called again.
func TaskRoundAtWork(st *store.Store) (began, ended func()) {
	s := &workSpan{}
	return s.begin, joinWork(st, s, nil)
}

// SessionAtWork lists a session that is neither a turn's nor a task's as at work
// until the returned func is called. One that a turn itself asks is part of it.
func SessionAtWork(ctx context.Context, st *store.Store) (ended func()) {
	if comms.TurnOf(ctx) != "" {
		return func() {}
	}
	began, ended := TaskRoundAtWork(st)
	began()
	return ended
}

// tasksInHand is each task that is in hand and waits for no later time: its round
// is about to begin, or its session may still be at one that this process did not
// start.
func (a *Agent) tasksInHand() []store.Task {
	tasks, err := a.store.ListTasks(store.TaskWorking, 200)
	if err != nil {
		a.log.Warn("could not read which tasks are at work", zap.Error(err))
	}
	return slices.DeleteFunc(tasks, func(t store.Task) bool { return t.NextActionAt != nil && t.NextActionAt.After(time.Now()) })
}

// anyCounts reports whether one of the sends counts as w's turn's own.
func (a *Agent) anyCounts(w *turnWork, rows []store.StoredChannelMessage) bool {
	return slices.ContainsFunc(a.whoseSends(w, rows), func(whose whoseSend) bool { return whose == itsOwn || whose == nobodySays })
}

// ledgerReach is how long before a send is on record as made the ledger may have
// it: it is written down first, and a slow provider may take that long.
const ledgerReach = 15 * time.Minute

// whoseSends says of each row whose it is, as seen from w's turn.
func (a *Agent) whoseSends(w *turnWork, rows []store.StoredChannelMessage) []whoseSend {
	if len(rows) == 0 {
		return nil
	}
	tasks := a.tasksInHand()
	return judgeSends(a.store, a.log, []string{w.evt.ID}, rows, func(at time.Time) bool {
		return w.besideAnother(at) || slices.ContainsFunc(tasks, func(t store.Task) bool { return !at.Before(t.CreatedAt.Truncate(time.Second)) })
	})
}

// judgeSends says of each row whose it is, for the turn that the ledger knows by
// ids. beside says whether something else was at work at a time. A stop and the
// start after it both judge by this.
func judgeSends(st *store.Store, log *zap.Logger, ids []string, rows []store.StoredChannelMessage, beside func(time.Time) bool) []whoseSend {
	ledger, err := store.ReadTwice(func() ([]comms.SendRecord, error) { return comms.Sends(st) })
	if err != nil {
		log.Warn("could not read whose the sends beside a turn are", zap.Strings("turn", ids), zap.Error(err))
	}
	key := func(chat, text string) string { return chat + "\x00" + strings.TrimSpace(text) }
	alike := map[string]int{}
	for _, r := range rows {
		alike[key(r.ChannelID, r.Content)]++
	}
	out := make([]whoseSend, len(rows))
	for i, r := range rows {
		k, found, mine := key(r.ChannelID, r.Content), false, false
		for _, s := range ledger {
			if key(s.Target, s.Text) != k || s.At.Before(r.CreatedAt.Add(-ledgerReach)) || s.At.After(r.CreatedAt.Add(time.Second)) {
				continue
			}
			own := slices.Contains(ids, s.Turn)
			mine = mine || own
			whose := anotherTurns
			switch {
			case s.Turn == "" || s.Repeat != "" || alike[k] > 1: // one entry stands for all sends of the same words
				whose = nobodySays
			case own:
				whose = itsOwn
			}
			if found && out[i] != whose {
				whose = nobodySays
			}
			out[i], found = whose, true
		}
		switch {
		case found && (mine || out[i] != nobodySays):
		case !found && err != nil:
			out[i] = nobodySays
		case beside(r.CreatedAt):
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
