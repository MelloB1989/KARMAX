package agent

import (
	"encoding/json"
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

// WithoutOthersSends drops from rows what the ledger of sends has under a turn
// that is shown to be of something else than t's request, which a process that is
// gone left open. What cannot be told stays: a send told of once too often is
// better than one made twice.
func WithoutOthersSends(st *store.Store, log *zap.Logger, t store.AgentTurn, rows []store.StoredChannelMessage) []store.StoredChannelMessage {
	if len(rows) == 0 || !comms.SendOnce() {
		return rows // nothing is written down of whose a send is
	}
	ledger, err := store.ReadTwice(func() ([]comms.SendRecord, error) { return comms.Sends(st) })
	if err != nil {
		log.Warn("could not read whose the sends since a request began are", zap.String("request", t.EventID), zap.Error(err))
		return rows
	}
	ids, seen := []string{t.EventID}, map[string]bool{"": true, t.EventID: true}
	for _, s := range ledger {
		if seen[s.Turn] {
			continue
		}
		seen[s.Turn] = true
		others, err := turnOfAnother(st, t, s.Turn)
		if err != nil {
			log.Warn("could not read what a turn that sent was for", zap.String("turn", s.Turn), zap.Error(err))
		}
		if !others {
			ids = append(ids, s.Turn)
		}
	}
	whose := judgeSends(st, log, ids, rows, func(time.Time) bool { return false })
	var out []store.StoredChannelMessage
	for i, r := range rows {
		if whose[i] != anotherTurns {
			out = append(out, r)
		}
	}
	return out
}

// turnOfAnother reports whether the turn the ledger knows by id is shown to have
// worked on something else than t's request.
func turnOfAnother(st *store.Store, t store.AgentTurn, id string) (bool, error) {
	if strings.HasPrefix(id, WorkflowTurn) {
		// A workflow's question sends under an id its request does not know: any
		// of those may be this one's, if it is such a question.
		return t.EventKind != RequestAsk, nil
	}
	events, err := store.ReadTwice(func() ([]string, error) { return st.EventsOfBatch(id) })
	if err != nil {
		return false, err
	}
	if len(events) == 0 {
		events = []string{id} // no lane turn: it goes by its event's id
	}
	for _, e := range events {
		if others, err := eventOfAnother(st, t.EventID, e); err != nil || !others {
			return false, err
		}
	}
	return true, nil
}

// eventOfAnother reports whether an event is shown to be about something else
// than request. The end of a delegation is about the request it was started for,
// also when that was started by the turn that heard of an earlier one's end.
func eventOfAnother(st *store.Store, request, event string) (bool, error) {
	for seen := map[string]bool{}; !seen[event]; {
		if event == request {
			return false, nil
		}
		seen[event] = true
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
		if row.turn.EventKind != string(bus.EventDelegationDone) {
			return true, nil
		}
		var e bus.Event
		if err := json.Unmarshal([]byte(row.turn.EventJSON), &e); err != nil {
			return false, err
		}
		if event, _ = e.Payload["origin_request"].(string); event == "" {
			return false, nil // nothing says what it was started for
		}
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
