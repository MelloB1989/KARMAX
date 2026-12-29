package agent

import (
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/comms"
	"github.com/MelloB1989/karmax/internal/store"
	"go.uber.org/zap"
)

// Whose a send was, asked by the process that starts after the one it was made
// in. A stop knows who was at work and the rows do not, so what a stop leaves
// open it leaves with a note, and the start believes the note before it judges
// anything. This is every state a chat's message can be in at a stop:
//
//	state                                  its row            the note
//	waiting in its chat's mailbox          open               none
//	taken out of it, its turn not begun    open               none
//	resumed by a start, waiting again      open, interrupted  none
//	put back after a stop cut it           open               none
//	arrived after the stop                 open               none
//	at work, its model not asked           open               none
//	at work, asked, its model not finished closed, or a task  no note
//	at work, finished, no answer           closed, or a task  no note
//	at work, finished, answer in doubt     closed, or a task  no note
//	at work, finished, answer counted      open               given
//	batched: in a lane, waiting or at work open               no note: the lane judges it by
//	                                                          its own record of sends
//	                                                          (lanes.readOutcome)
//
// "none" says that nothing in the chat is its answer, whatever went there or
// still will: no turn of its own can have sent it. "given" says that it has its
// answer. "The answer in doubt" (eitherOnes) counts for nothing: a turn that a
// stop cut and that did nothing else is put back, which is the fourth row.
//
// As a noted message's turn begins, its note becomes the list of what the chat
// had by then: only what comes later can be its answer (noteBegins). A lane's
// turn deletes the notes of its events as it begins, and what closes the row
// deletes the note (store.NoteOpenTurn).
//
// A process that was killed wrote no note. Then the rows say whose a send may
// have been (besideBeforeStart).

const (
	answerNone  = "none"
	answerGiven = "given"
)

// answerNote is what is written down of an open message.
type answerNote struct {
	Answer string   `json:"answer,omitempty"` // answerNone or answerGiven; empty once its turn has begun again
	Not    []string `json:"not,omitempty"`    // messages in the chat that are not its answer
}

// answerNoteKept is longer than anybody waits for an answer.
const answerNoteKept = 30 * 24 * time.Hour

// noteAnswer writes down what a stop knows of the answer of a message it leaves
// open.
func (a *Agent) noteAnswer(e bus.Event, answer string) { a.writeNote(e, answerNote{Answer: answer}) }

// noteIfStopped notes a message that comes after the stop: it waits for the next
// run. The caller holds a.mu.
func (a *Agent) noteIfStopped(e bus.Event) {
	if a.ctx != nil && a.ctx.Err() != nil {
		a.noteAnswer(e, answerNone)
	}
}

// noteBegins is called as a message's turn begins. Without a note there is
// nothing to do: its row says from when a send may be its answer.
func (a *Agent) noteBegins(e bus.Event) {
	if a.store == nil || !answersInChat(e) {
		return
	}
	if _, found, err := a.store.TurnNote(e.ID); err == nil && !found {
		return
	}
	// As many as the start looks at. A list that broke off is still of use.
	rows, _ := a.store.ListChannelMessages(chatOf(e), 20)
	var n answerNote
	for _, r := range rows {
		if strings.EqualFold(r.Direction, "outbound") {
			n.Not = append(n.Not, r.ID)
		}
	}
	a.writeNote(e, n)
}

func (a *Agent) writeNote(e bus.Event, n answerNote) {
	if a.store == nil || !answersInChat(e) {
		return
	}
	raw, _ := json.Marshal(n)
	if _, err := a.store.NoteOpenTurn(e.ID, string(raw), answerNoteKept); err != nil {
		a.log.Warn("could not write down whether a message has its answer; the next start judges it by the rows", zap.String("event", e.ID), zap.Error(err))
	}
}

// answersInChat: only a chat's message is answered by what is sent to its chat.
func answersInChat(e bus.Event) bool {
	return e.Kind == bus.EventCommsMessage && e.ID != "" && chatOf(e) != ""
}

// SpokeBeforeStart reports whether a turn that a process which is gone left open
// had given its answer. said is what went to its chat after it began.
func SpokeBeforeStart(st *store.Store, log *zap.Logger, t store.AgentTurn, said []store.StoredChannelMessage) bool {
	if raw, found, err := st.TurnNote(t.EventID); err != nil {
		log.Warn("could not read what a stop wrote down of a turn's answer", zap.String("event", t.EventID), zap.Error(err))
	} else if found {
		var n answerNote
		_ = json.Unmarshal([]byte(raw), &n)
		if n.Answer != "" {
			return n.Answer == answerGiven
		}
		said = slices.DeleteFunc(said, func(r store.StoredChannelMessage) bool { return slices.Contains(n.Not, r.ID) })
	}
	if len(said) == 0 {
		return false
	}
	if !comms.SendOnce() {
		return true // nothing is written down of whose a send is
	}
	batches, err := st.BatchesOf(t.EventID)
	if err != nil {
		log.Warn("could not read which lane turns a message was in", zap.String("event", t.EventID), zap.Error(err))
	}
	whose := judgeSends(st, log, append(batches, t.EventID), said, besideBeforeStart(st, log, t))
	return slices.ContainsFunc(whose, func(w whoseSend) bool { return w == itsOwn || w == nobodySays })
}

// SentForRequest is what went out since t's request began, in the words of the
// task that goes on with it: own is what is shown to be the request's, perhaps
// what nothing shows to be its or another's. What is shown to be another's is in
// neither. Told of once too often is better than sent twice. posts are the loops'
// and the daemon's own that may be the request's in the same way (a job it ran
// may have sent them): apart, for most of them are not.
func SentForRequest(st *store.Store, log *zap.Logger, t store.AgentTurn, since time.Time) (own, perhaps, posts []string) {
	since = since.Truncate(time.Second)
	all, err := store.ReadTwice(func() ([]store.StoredChannelMessage, error) { return st.ListOutboundSince(since, math.MaxInt) })
	unread := err != nil
	if err != nil {
		log.Warn("could not list what a request had sent", zap.String("request", t.EventID), zap.Error(err))
	}
	rows := slices.DeleteFunc(slices.Clone(all), func(m store.StoredChannelMessage) bool { return !comms.IsAnswerProducer(m.SenderID) })
	automatic := slices.DeleteFunc(slices.Clone(all), func(m store.StoredChannelMessage) bool {
		return comms.IsAnswerProducer(m.SenderID) || strings.TrimSpace(m.Content) == ackMessage
	})
	line := func(chat, text string) string {
		return fmt.Sprintf("sent to %s: %q", chat, strings.ToValidUTF8(truncateStr(text, 120), ""))
	}
	var ledger []comms.SendRecord
	if comms.SendOnce() {
		if ledger, err = store.ReadTwice(func() ([]comms.SendRecord, error) { return comms.Sends(st) }); err != nil {
			unread = true
			log.Warn("could not read whose the sends since a request began are", zap.String("request", t.EventID), zap.Error(err))
		}
	}

	batches, err := st.BatchesOf(t.EventID)
	if err != nil {
		log.Warn("could not read which lane turns a request was in", zap.String("request", t.EventID), zap.Error(err))
	}
	its := append(batches, t.EventID)
	others := map[string]bool{"": false}
	maybe := slices.Clone(its)
	for _, s := range ledger {
		if _, seen := others[s.Turn]; seen || slices.Contains(its, s.Turn) {
			continue
		}
		other, err := turnOfAnother(st, t.EventID, s.Turn)
		if err != nil {
			log.Warn("could not read what a turn that sent was for", zap.String("turn", s.Turn), zap.Error(err))
		}
		if others[s.Turn] = other; !other {
			maybe = append(maybe, s.Turn)
		}
	}

	if len(ledger) == 0 { // nothing is written down of whose a send is
		for _, r := range rows {
			perhaps = append(perhaps, MaybeSent+line(r.ChannelID, r.Content))
		}
		for _, r := range automatic {
			posts = append(posts, MaybeSent+line(r.ChannelID, r.Content))
		}
	} else {
		never := func(time.Time) bool { return false }
		shown, possible := judgeSends(st, log, its, rows, never), judgeSends(st, log, maybe, rows, never)
		for i, r := range rows {
			switch {
			case shown[i] == itsOwn && onLedger(ledger, r):
				own = append(own, line(r.ChannelID, r.Content))
			case possible[i] != anotherTurns:
				perhaps = append(perhaps, MaybeSent+line(r.ChannelID, r.Content))
			}
		}
		for i, whose := range judgeSends(st, log, maybe, automatic, never) {
			if whose != anotherTurns {
				posts = append(posts, MaybeSent+line(automatic[i].ChannelID, automatic[i].Content))
			}
		}
	}

	// What reached its provider and has no row: the process died in between, or
	// that way of sending leaves none.
	for _, s := range ledger {
		mine := slices.Contains(its, s.Turn)
		if !s.Wire || !mine && (others[s.Turn] || s.At.Before(since)) ||
			slices.ContainsFunc(all, func(r store.StoredChannelMessage) bool { return sameSend(s, r) }) {
			continue
		}
		switch sent := s.State == comms.SendSent; {
		case mine && sent:
			own = append(own, line(s.Target, s.Text))
		case mine:
			own = append(own, "may or may not have been sent, look there first: "+strings.TrimPrefix(line(s.Target, s.Text), "sent "))
		case sent:
			perhaps = append(perhaps, MaybeSent+line(s.Target, s.Text))
		default:
			perhaps = append(perhaps, "may or may not have been sent, by this turn or by something else, look there first: "+strings.TrimPrefix(line(s.Target, s.Text), "sent "))
		}
	}
	if unread {
		own = append(own, SentUnread)
	}
	return own, perhaps, posts
}

// sameSend reports whether r is the row of the send that s wrote down.
func sameSend(s comms.SendRecord, r store.StoredChannelMessage) bool {
	return s.Target == r.ChannelID && strings.TrimSpace(s.Text) == strings.TrimSpace(r.Content) &&
		!s.At.Before(r.CreatedAt.Add(-ledgerReach)) && !s.At.After(r.CreatedAt.Add(time.Second))
}

// onLedger reports whether the ledger has the send of r at all: judgeSends takes
// one it does not have for the turn's own when nothing else was at work.
func onLedger(ledger []comms.SendRecord, r store.StoredChannelMessage) bool {
	return slices.ContainsFunc(ledger, func(s comms.SendRecord) bool { return sameSend(s, r) })
}

// turnOfAnother reports whether the turn the ledger knows by id is shown to have
// worked on something else than request. A workflow's question never is: its id
// says neither which request it is nor what started the workflow.
func turnOfAnother(st *store.Store, request, id string) (bool, error) {
	if strings.HasPrefix(id, WorkflowTurn) {
		return false, nil
	}
	events, err := store.ReadTwice(func() ([]string, error) { return st.EventsOfBatch(id) })
	if err != nil {
		return false, err
	}
	if len(events) == 0 {
		events = []string{id} // no lane turn: it goes by its event's id
	}
	for _, e := range events {
		if others, err := eventOfAnother(st, request, e); err != nil || !others {
			return false, err
		}
	}
	return true, nil
}

// eventOfAnother reports whether an event is shown to be about something else
// than request: only a message and another request are. Anything else (a job, a
// timer, the end of a delegation, a webhook) may be there because of request, and
// nothing written down says for certain that it is not.
func eventOfAnother(st *store.Store, request, event string) (bool, error) {
	if event == request {
		return false, nil
	}
	type found struct {
		turn store.AgentTurn
		ok   bool
	}
	row, err := store.ReadTwice(func() (f found, err error) {
		f.turn, f.ok, err = st.AgentTurnByEvent(event)
		return f, err
	})
	if err != nil || !row.ok {
		return false, err
	}
	switch row.turn.EventKind {
	case string(bus.EventCommsMessage), RequestAsk, RequestChat:
		return true, nil
	}
	return false, nil
}

// besideBeforeStart says whether something else may have been at work at a time
// before this process: a turn that was open then, or a task that was in hand or
// has been touched since. The rows do not say when a model was asked or when a
// round began, so this takes in more than was at work, never less of these two.
func besideBeforeStart(st *store.Store, log *zap.Logger, t store.AgentTurn) func(time.Time) bool {
	turns, err := st.TurnsBeside(t, t.StartedAt)
	if err != nil {
		log.Warn("could not read which turns were at work", zap.String("event", t.EventID), zap.Error(err))
	}
	// A chat's messages are answered one at a time: another of the same chat was
	// waiting, or was over before this one began.
	key := func(o store.AgentTurn) string {
		var e bus.Event
		_ = json.Unmarshal([]byte(o.EventJSON), &e)
		return o.AgentID + "\x00" + o.EventKind + "\x00" + chatOf(e)
	}
	own := key(t)
	turns = slices.DeleteFunc(turns, func(o store.AgentTurn) bool { return o.EventKind == t.EventKind && key(o) == own })
	tasks, err := st.ListTasks("", 200)
	if err != nil {
		log.Warn("could not read which tasks were at work", zap.Error(err))
	}
	return func(at time.Time) bool {
		return slices.ContainsFunc(turns, func(o store.AgentTurn) bool {
			return !at.Before(o.StartedAt.Truncate(time.Second)) && (o.FinishedAt == nil || !at.After(*o.FinishedAt))
		}) || slices.ContainsFunc(tasks, func(k store.Task) bool {
			return !at.Before(k.CreatedAt.Truncate(time.Second)) && (k.Status == store.TaskWorking || !at.After(k.UpdatedAt))
		})
	}
}
