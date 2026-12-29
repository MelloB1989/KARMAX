package store

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"
)

// Lanes: events waiting for an agent turn, and the turns that took them.
//
// The bus moves past an event once the agent has it, so from then on this is
// where it lives. An event is open until the turn it was in is over; a turn
// takes its events, and gives them up, in one transaction each. Whatever is
// open when a process starts is what the last one did not finish.

// Lane event and batch states.
const (
	LaneOpenStatus = "open"
	LaneDone       = "done"
	LaneFailed     = "failed" // the turn ended in an error; it is not run again
	LaneDead       = "dead"   // it kept killing the process, or its turn
	laneSplit      = "split"  // a batch taken apart; its events are open again
	laneReleased   = "released"
	// LaneParkedStatus is news that came while more waited than may, and
	// before anything screened it: kept here, not in memory, until there is room.
	LaneParkedStatus = "parked"
)

// What AddLaneEvent found.
const (
	LaneAdded  = "added"
	LaneOpen   = "open"   // already here and not finished
	LaneClosed = "closed" // already here and over
	LaneParked = "parked" // already here, parked
)

// LaneEvent is one event waiting for, or in, an agent turn.
type LaneEvent struct {
	EventID, AgentID, Lane, Item string
	// Pos is the order events were accepted in.
	Pos       int64
	EventJSON string
	// Screened: EventJSON carries the screener's verdict.
	Screened bool
	// BatchID is the turn that took it; "" while it waits.
	BatchID string
	// Attempts is how many turns that took it have started.
	Attempts int
	// Status an event is stored with: "" is open. One whose turn ended before
	// it could be stored is stored closed.
	Status    string
	CreatedAt time.Time
	// UpdatedAt is when it was last changed, as when it was screened
	// (OpenLanes only).
	UpdatedAt time.Time
}

// TurnBatch is one turn and the events it took, in order.
type TurnBatch struct {
	ID, AgentID     string
	EventIDs, Lanes []string
	Attempt         int
	// StartedAt is when its first attempt began.
	StartedAt time.Time
	// Acted is what the turn began that a read does not (MarkBatchActed).
	Acted string
}

// Turn send states. A send found unknown after a crash may or may not have
// reached anybody.
const (
	SendUnknown = "sending"
	SendSent    = "sent"
	SendFailed  = "failed"
)

// TurnSend is one thing a turn sent, recorded before it went and after.
type TurnSend struct {
	ID, BatchID, ChannelID, Chat, Thread, Content, Status string
	// Final is the turn's own answer, as opposed to something it sent on the way.
	Final     bool
	CreatedAt time.Time
	// Kind is the type of its channel when the send was read from the record
	// of messages; the table of sends does not have it.
	Kind string `json:",omitempty"`
}

func laneMillis(t time.Time) int64 {
	if t.IsZero() {
		t = time.Now()
	}
	return t.UnixMilli()
}

// AddLaneEvent stores an event, and says whether it was new.
func (s *Store) AddLaneEvent(e LaneEvent) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	at := laneMillis(e.CreatedAt)
	if e.Status == "" {
		e.Status = LaneOpenStatus
	}
	res, err := s.exec(`
INSERT OR IGNORE INTO lane_events (event_id, agent_id, lane, item, pos, event_json, screened, status, created_at, updated_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		e.EventID, e.AgentID, e.Lane, e.Item, e.Pos, e.EventJSON, boolInt(e.Screened), e.Status, at, at)
	if err != nil {
		return "", err
	}
	if n, err := res.RowsAffected(); err != nil {
		return "", err
	} else if n > 0 {
		return LaneAdded, nil
	}
	var status string
	if err := s.queryRow(`SELECT status FROM lane_events WHERE event_id = ?`, e.EventID).Scan(&status); err != nil {
		return "", err
	}
	switch status {
	case LaneOpenStatus:
		return LaneOpen, nil
	case LaneParkedStatus:
		return LaneParked, nil
	case laneReleased:
		// Given back while lanes were off, and still not finished.
		if _, err := s.exec(`UPDATE lane_events SET lane = ?, item = ?, pos = ?, event_json = ?, screened = ?, status = ?, batch_id = '', updated_at = ?
WHERE event_id = ? AND status = ?`, e.Lane, e.Item, e.Pos, e.EventJSON, boolInt(e.Screened), e.Status, at, e.EventID, laneReleased); err != nil {
			return "", err
		}
		return LaneAdded, nil
	}
	return LaneClosed, nil
}

// SetLaneEventScreened keeps the screener's verdict, and the item the event
// was found to be about, at the time it was screened (zero: now).
func (s *Store) SetLaneEventScreened(eventID, eventJSON, item string, at time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.exec(`UPDATE lane_events SET event_json = ?, item = ?, screened = 1, updated_at = ? WHERE event_id = ? AND status = 'open'`,
		eventJSON, item, laneMillis(at), eventID)
	return err
}

// CloseLaneEvent ends an event no turn is needed for.
func (s *Store) CloseLaneEvent(eventID, status, why string) error {
	return s.laneTx(func(tx *Tx) error { return closeLaneEvents(tx, []string{eventID}, status, why) })
}

// StartTurnBatch records a turn taking its events. Starting a batch that is
// already recorded is its next attempt.
func (s *Store) StartTurnBatch(b TurnBatch) error {
	if len(b.EventIDs) == 0 {
		return fmt.Errorf("a turn with no events")
	}
	ids, _ := json.Marshal(b.EventIDs)
	lanes, _ := json.Marshal(b.Lanes)
	return s.laneTx(func(tx *Tx) error {
		res, err := tx.Exec(`UPDATE turn_batches SET attempt = attempt + 1, status = 'open' WHERE id = ?`, b.ID)
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err != nil {
			return err
		} else if n == 0 {
			if _, err := tx.Exec(`
INSERT INTO turn_batches (id, agent_id, lanes, event_ids, status, attempt, started_at) VALUES (?, ?, ?, ?, 'open', 1, ?)`,
				b.ID, b.AgentID, string(lanes), string(ids), laneMillis(b.StartedAt)); err != nil {
				return err
			}
		}
		in, args := idList(b.EventIDs)
		now := time.Now()
		if _, err := tx.Exec(`UPDATE lane_events SET batch_id = ?, attempts = attempts + 1, updated_at = ? WHERE status = 'open' AND event_id IN (`+in+`)`,
			append([]any{b.ID, laneMillis(now)}, args...)...); err != nil {
			return err
		}
		// The journal row says the same, for a process without lanes to resume.
		_, err = tx.Exec(`
UPDATE agent_turns SET status = 'running', started_at = ?, finished_at = NULL, error = '',
	attempt = (SELECT attempts FROM lane_events WHERE lane_events.event_id = agent_turns.event_id)
WHERE status IN ('running', 'interrupted') AND event_id IN (`+in+`)
  AND event_id IN (SELECT event_id FROM lane_events WHERE status = 'open')`, append([]any{now}, args...)...)
		if err == nil {
			// What a stop noted of them is of before this turn, which may answer them.
			_, err = tx.Exec(`DELETE FROM kv_memory WHERE grp = ? AND key IN (`+in+`)`, append([]any{turnNotesGroup}, args...)...)
		}
		return err
	})
}

// FinishTurnBatch ends a turn and acknowledges every event in it.
func (s *Store) FinishTurnBatch(id, status, why string) error {
	return s.laneTx(func(tx *Tx) error {
		ids, err := batchEvents(tx, id)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(`UPDATE turn_batches SET status = ?, error = ?, finished_at = ? WHERE id = ?`,
			status, why, laneMillis(time.Time{}), id); err != nil {
			return err
		}
		return closeLaneEvents(tx, ids, status, why)
	})
}

// SplitTurnBatch takes a turn apart: its events wait again, each remembering
// how many turns it has been in. died is whether this one ended the process: a
// turn that only failed does not count against them.
func (s *Store) SplitTurnBatch(id string, died bool) error {
	return s.laneTx(func(tx *Tx) error {
		now := laneMillis(time.Time{})
		if _, err := tx.Exec(`UPDATE lane_events SET batch_id = '', attempts = attempts - ?, updated_at = ? WHERE batch_id = ? AND status = 'open'`,
			boolInt(!died), now, id); err != nil {
			return err
		}
		_, err := tx.Exec(`UPDATE turn_batches SET status = ?, finished_at = ? WHERE id = ?`, laneSplit, now, id)
		return err
	})
}

// ForgetTurnStart takes a turn's latest start off what its events are allowed:
// it was cut off for a reason that is not theirs.
func (s *Store) ForgetTurnStart(id string) error {
	return s.laneTx(func(tx *Tx) error {
		_, err := tx.Exec(`UPDATE lane_events SET attempts = attempts - 1 WHERE batch_id = ? AND status = 'open' AND attempts > 0`, id)
		return err
	})
}

// OpenLanes is everything an agent has not finished: its events in order, and
// the turns some of them are in.
func (s *Store) OpenLanes(agentID string) ([]LaneEvent, []TurnBatch, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	rows, err := s.query(`
SELECT event_id, agent_id, lane, item, pos, event_json, screened, batch_id, attempts, created_at, updated_at
FROM lane_events WHERE agent_id = ? AND status = 'open' ORDER BY pos, event_id`, agentID)
	if err != nil {
		return nil, nil, err
	}
	var evs []LaneEvent
	for rows.Next() {
		var e LaneEvent
		var screened int
		var at, up int64
		if err := rows.Scan(&e.EventID, &e.AgentID, &e.Lane, &e.Item, &e.Pos, &e.EventJSON, &screened, &e.BatchID, &e.Attempts, &at, &up); err != nil {
			rows.Close()
			return nil, nil, err
		}
		e.Screened, e.CreatedAt, e.UpdatedAt = screened != 0, time.UnixMilli(at), time.UnixMilli(up)
		evs = append(evs, e)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, nil, err
	}
	rows, err = s.query(`
SELECT id, agent_id, lanes, event_ids, attempt, started_at, acted FROM turn_batches
WHERE agent_id = ? AND status = 'open' ORDER BY started_at, id`, agentID)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	var bs []TurnBatch
	for rows.Next() {
		var b TurnBatch
		var lanes, ids string
		var at int64
		if err := rows.Scan(&b.ID, &b.AgentID, &lanes, &ids, &b.Attempt, &at, &b.Acted); err != nil {
			return nil, nil, err
		}
		if err := json.Unmarshal([]byte(ids), &b.EventIDs); err != nil {
			return nil, nil, fmt.Errorf("turn %s: %w", b.ID, err)
		}
		_ = json.Unmarshal([]byte(lanes), &b.Lanes)
		b.StartedAt = time.UnixMilli(at)
		bs = append(bs, b)
	}
	return evs, bs, rows.Err()
}

// ParkedLaneEvents is the oldest of an agent's parked events, at most limit.
//
// Each chat's oldest first, the chats in turns: the oldest of every chat,
// then the second of every chat, so that one chat's many never hold another's.
func (s *Store) ParkedLaneEvents(agentID string, limit int) ([]LaneEvent, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	rows, err := s.query(`
SELECT event_id, agent_id, lane, pos, event_json, created_at FROM (
  SELECT *, ROW_NUMBER() OVER (PARTITION BY lane ORDER BY pos, event_id) AS turn
  FROM lane_events WHERE agent_id = ? AND status = 'parked')
ORDER BY turn, pos, event_id LIMIT ?`, agentID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var evs []LaneEvent
	for rows.Next() {
		var e LaneEvent
		var at int64
		if err := rows.Scan(&e.EventID, &e.AgentID, &e.Lane, &e.Pos, &e.EventJSON, &at); err != nil {
			return nil, err
		}
		e.Status, e.CreatedAt = LaneParkedStatus, time.UnixMilli(at)
		evs = append(evs, e)
	}
	return evs, rows.Err()
}

// ParkedLanes counts an agent's parked events, and says when the oldest came.
func (s *Store) ParkedLanes(agentID string) (n int, since time.Time, err error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	var at int64
	if err := s.queryRow(`SELECT COUNT(*), COALESCE(MIN(created_at), 0) FROM lane_events WHERE agent_id = ? AND status = 'parked'`,
		agentID).Scan(&n, &at); err != nil {
		return 0, time.Time{}, err
	}
	if n > 0 {
		since = time.UnixMilli(at)
	}
	return n, since, nil
}

// ParkedByLane counts an agent's parked events in each lane.
func (s *Store) ParkedByLane(agentID string) (map[string]int, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	rows, err := s.query(`SELECT lane, COUNT(*) FROM lane_events WHERE agent_id = ? AND status = 'parked' GROUP BY lane`, agentID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]int{}
	for rows.Next() {
		var lane string
		var n int
		if err := rows.Scan(&lane, &n); err != nil {
			return nil, err
		}
		out[lane] = n
	}
	return out, rows.Err()
}

// UnparkLaneEvent opens a parked event, and reports whether it was parked.
func (s *Store) UnparkLaneEvent(eventID string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	res, err := s.exec(`UPDATE lane_events SET status = 'open', updated_at = ? WHERE event_id = ? AND status = 'parked'`,
		laneMillis(time.Time{}), eventID)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// CloseFinishedLanes closes the open events whose turn the journal says is
// over, and reports how many. A process without lanes takes up what they had
// waiting from the journal, and finishes it there.
func (s *Store) CloseFinishedLanes(agentID string) (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	res, err := s.exec(`
UPDATE lane_events SET status = ?, error = 'finished outside its lane', event_json = '', updated_at = ?
WHERE agent_id = ? AND status IN ('open', 'parked')
  AND event_id IN (SELECT event_id FROM agent_turns WHERE status NOT IN ('running', 'interrupted'))`,
		LaneDone, laneMillis(time.Time{}), agentID)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// ReleaseLanes gives an agent's open events back to the journal, as turns
// that were interrupted, for a process that runs without lanes. An event that
// never started counts from now, so an answer to an earlier message in its
// chat is not taken for its own. With nothing open it only reads.
func (s *Store) ReleaseLanes(agentID string) (int, error) {
	n := 0
	var open bool
	if err := s.queryRow(`SELECT EXISTS (SELECT 1 FROM lane_events WHERE agent_id = ? AND status IN ('open', 'parked'))
OR EXISTS (SELECT 1 FROM turn_batches WHERE agent_id = ? AND status = 'open')`, agentID, agentID).Scan(&open); err != nil || !open {
		return 0, err
	}
	err := s.laneTx(func(tx *Tx) error {
		if _, err := tx.Exec(`
UPDATE agent_turns SET status = 'running', finished_at = NULL, error = ''
WHERE status = 'interrupted' AND event_id IN (SELECT event_id FROM lane_events WHERE agent_id = ? AND status IN ('open', 'parked'))`, agentID); err != nil {
			return err
		}
		if _, err := tx.Exec(`
UPDATE agent_turns SET attempt = 1, started_at = ?
WHERE status = 'running' AND event_id IN (SELECT event_id FROM lane_events WHERE agent_id = ? AND status IN ('open', 'parked') AND batch_id = '')`,
			time.Now(), agentID); err != nil {
			return err
		}
		now := laneMillis(time.Time{})
		res, err := tx.Exec(`UPDATE lane_events SET status = ?, event_json = '', updated_at = ? WHERE agent_id = ? AND status IN ('open', 'parked')`,
			laneReleased, now, agentID)
		if err != nil {
			return err
		}
		if c, err := res.RowsAffected(); err == nil {
			n = int(c)
		}
		_, err = tx.Exec(`UPDATE turn_batches SET status = ?, finished_at = ? WHERE agent_id = ? AND status = 'open'`, laneReleased, now, agentID)
		return err
	})
	return n, err
}

// MoveLaneItem makes what waits for one item wait for another: the two were
// found to be the same.
func (s *Store) MoveLaneItem(agentID, from, to string) (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	res, err := s.exec(`UPDATE lane_events SET item = ?, updated_at = ? WHERE agent_id = ? AND item = ? AND status = 'open'`,
		to, laneMillis(time.Time{}), agentID, from)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// BeginTurnSend records a send before it goes.
func (s *Store) BeginTurnSend(t TurnSend) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	at := laneMillis(t.CreatedAt)
	_, err := s.exec(`
INSERT INTO turn_sends (id, batch_id, channel_id, chat, thread, content, final, status, created_at, updated_at)
VALUES (?, ?, ?, ?, ?, ?, ?, 'sending', ?, ?)`, t.ID, t.BatchID, t.ChannelID, t.Chat, t.Thread, t.Content, boolInt(t.Final), at, at)
	return err
}

// EndTurnSend records what became of it.
func (s *Store) EndTurnSend(id string, sent bool) error {
	status := SendFailed
	if sent {
		status = SendSent
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.exec(`UPDATE turn_sends SET status = ?, updated_at = ? WHERE id = ?`, status, laneMillis(time.Time{}), id)
	return err
}

// OtherSends is what turns other than this one sent, or may have, since a time.
func (s *Store) OtherSends(batchID string, since time.Time) ([]TurnSend, error) {
	all, err := s.OtherSendsTried(batchID, since)
	return slices.DeleteFunc(all, func(t TurnSend) bool { return t.Status == SendFailed }), err
}

// OtherSendsTried is OtherSends with those on record as failed: one whose outcome
// nobody knows is closed as failed too, and may have arrived.
func (s *Store) OtherSendsTried(batchID string, since time.Time) ([]TurnSend, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	rows, err := s.query(`SELECT batch_id, chat, content, status FROM turn_sends WHERE batch_id <> ? AND created_at >= ?`,
		batchID, laneMillis(since))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []TurnSend
	for rows.Next() {
		var t TurnSend
		if err := rows.Scan(&t.BatchID, &t.Chat, &t.Content, &t.Status); err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// EventsOfBatch is the events a lane turn took; none when there is no such turn.
func (s *Store) EventsOfBatch(id string) ([]string, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	var events string
	err := s.queryRow(`SELECT event_ids FROM turn_batches WHERE id = ?`, id).Scan(&events)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var ids []string
	err = json.Unmarshal([]byte(events), &ids)
	return ids, err
}

// BatchesOf is the lane turns an event was in.
func (s *Store) BatchesOf(eventID string) ([]string, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	id, _ := json.Marshal(eventID)
	rows, err := s.query(`SELECT id, event_ids FROM turn_batches WHERE event_ids LIKE ?`, "%"+string(id)+"%")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var batch, events string
		if err := rows.Scan(&batch, &events); err != nil {
			return out, err
		}
		var ids []string
		if json.Unmarshal([]byte(events), &ids) == nil && slices.Contains(ids, eventID) {
			out = append(out, batch)
		}
	}
	return out, rows.Err()
}

// TurnSends is what a turn sent, in order.
func (s *Store) TurnSends(batchID string) ([]TurnSend, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	rows, err := s.query(`
SELECT id, batch_id, channel_id, chat, thread, content, final, status, created_at FROM turn_sends WHERE batch_id = ? ORDER BY created_at, id`, batchID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []TurnSend
	for rows.Next() {
		var t TurnSend
		var final int
		var at int64
		if err := rows.Scan(&t.ID, &t.BatchID, &t.ChannelID, &t.Chat, &t.Thread, &t.Content, &final, &t.Status, &at); err != nil {
			return nil, err
		}
		t.Final, t.CreatedAt = final != 0, time.UnixMilli(at)
		out = append(out, t)
	}
	return out, rows.Err()
}

// PruneLanes drops what finished before a time. Events that died stay, so a
// permanent failure stays visible.
func (s *Store) PruneLanes(before time.Time) (int64, error) {
	var n int64
	err := s.laneTx(func(tx *Tx) error {
		cut := laneMillis(before)
		if _, err := tx.Exec(`
DELETE FROM turn_sends WHERE batch_id IN (SELECT id FROM turn_batches WHERE status <> 'open' AND finished_at < ?)`, cut); err != nil {
			return err
		}
		if _, err := tx.Exec(`DELETE FROM turn_batches WHERE status <> 'open' AND finished_at < ?`, cut); err != nil {
			return err
		}
		if _, err := tx.Exec(`DELETE FROM turn_runs WHERE started_at < ?`, cut); err != nil {
			return err
		}
		res, err := tx.Exec(`DELETE FROM lane_events WHERE status NOT IN ('open', 'parked', 'dead') AND updated_at < ?`, cut)
		if err != nil {
			return err
		}
		n, _ = res.RowsAffected()
		return nil
	})
	return n, err
}

// closeLaneEvents ends events and their journal rows. A row that is over
// already, or that a task took over, keeps saying so.
func closeLaneEvents(tx *Tx, ids []string, status, why string) error {
	if len(ids) == 0 {
		return nil
	}
	in, args := idList(ids)
	if _, err := tx.Exec(`UPDATE lane_events SET status = ?, error = ?, event_json = '', updated_at = ? WHERE status = 'open' AND event_id IN (`+in+`)`,
		append([]any{status, why, laneMillis(time.Time{})}, args...)...); err != nil {
		return err
	}
	turn := TurnOK
	switch status {
	case LaneFailed:
		turn = TurnFailed
	case LaneDead:
		turn = TurnDead
	}
	_, err := tx.Exec(`UPDATE agent_turns SET status = ?, finished_at = ?, error = ? WHERE status IN ('running', 'interrupted') AND event_id IN (`+in+`)`,
		append([]any{turn, time.Now(), why}, args...)...)
	if err == nil {
		_, err = tx.Exec(`DELETE FROM kv_memory WHERE grp = ? AND key IN (`+in+`)`, append([]any{turnNotesGroup}, args...)...)
	}
	return err
}

func batchEvents(tx *Tx, id string) ([]string, error) {
	var raw string
	if err := tx.QueryRow(`SELECT event_ids FROM turn_batches WHERE id = ?`, id).Scan(&raw); err != nil {
		if err == sql.ErrNoRows {
			return nil, fmt.Errorf("no turn %s", id)
		}
		return nil, err
	}
	var ids []string
	return ids, json.Unmarshal([]byte(raw), &ids)
}

func idList(ids []string) (string, []any) {
	args := make([]any, len(ids))
	for i, id := range ids {
		args[i] = id
	}
	return strings.TrimSuffix(strings.Repeat("?, ", len(ids)), ", "), args
}

// laneTx runs fn in one transaction: all of it, or none.
func (s *Store) laneTx(fn func(*Tx) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	tx, err := s.begin()
	if err != nil {
		return err
	}
	if err := fn(tx); err != nil {
		_ = tx.Rollback()
		return err
	}
	return tx.Commit()
}
