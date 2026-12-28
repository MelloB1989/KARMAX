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
// in. A stop that leaves a message's turn open writes down what is in its chat
// and is not its answer, and the start keeps to that: who was at work is known
// only while the process lives. After a crash there is no such note, and the
// journal of turns and the tasks say who may have been at work.

// notAnswersGroup has, by event, the ids of those messages.
const notAnswersGroup = "agent.not_answers"

// notAnswersKept is longer than anybody waits for an answer.
const notAnswersKept = 30 * 24 * time.Hour

// noteNotAnswers writes down what the turn's chat has that is not its answer, as
// the turn is left open for the next start.
func (a *Agent) noteNotAnswers(w *turnWork) {
	chat := chatOf(w.evt)
	if a.store == nil || w.evt.Kind != bus.EventCommsMessage || chat == "" {
		return
	}
	// As many as the start looks at. A list that broke off is still of use.
	rows, _ := a.store.ListChannelMessages(chat, 20)
	own, _ := a.replyRows(nil, chat, w.since().Truncate(time.Second), w.olderSends())
	counts := map[string]bool{}
	for i, whose := range a.whoseSends(w, own) {
		counts[own[i].ID] = whose == itsOwn || whose == nobodySays
	}
	ids := []string{}
	for _, r := range rows {
		if strings.EqualFold(r.Direction, "outbound") && !counts[r.ID] {
			ids = append(ids, r.ID)
		}
	}
	raw, _ := json.Marshal(ids)
	if err := a.store.KVSet(notAnswersGroup, w.evt.ID, string(raw), notAnswersKept); err != nil {
		a.log.Warn("could not write down what is not a turn's answer; the next start judges it anew", zap.String("event", w.evt.ID), zap.Error(err))
	}
}

// SpokeBeforeStart reports whether one of the messages that went to a turn's chat
// after it began, in a process that is gone, counts as the turn's own.
func SpokeBeforeStart(st *store.Store, log *zap.Logger, t store.AgentTurn, said []store.StoredChannelMessage) bool {
	if raw, found, err := st.KVGet(notAnswersGroup, t.EventID); err != nil {
		log.Warn("could not read what a stop found not to be a turn's answer", zap.String("event", t.EventID), zap.Error(err))
	} else if found {
		var ids []string
		_ = json.Unmarshal([]byte(raw), &ids)
		said = slices.DeleteFunc(said, func(r store.StoredChannelMessage) bool { return slices.Contains(ids, r.ID) })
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
