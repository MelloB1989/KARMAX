package store

import (
	"database/sql"
	"errors"
	"fmt"
)

// WorkDecisionRow is one stored routing decision. Applied is 1 once the event
// is on its item and in the route log. Waiting is 1 while the model still has
// to be asked about it.
type WorkDecisionRow struct {
	EventID, BusID, Boundary, Chat, MsgID string
	At, Placed                            int64
	Applied, Waiting                      int
	How, Reason                           string
	Doc                                   string
}

const workDecisionCols = `event_id, bus_id, boundary, chat, msg_id, at, placed, applied, waiting, how, reason, doc`

// Decision is what was decided about an event, if anything was.
func (t *WorkTx) Decision(eventID string) (WorkDecisionRow, bool, error) {
	return workOne(t.q.QueryRow(`SELECT `+workDecisionCols+` FROM work_decisions WHERE event_id = ?`, eventID), scanWorkDecision)
}

func scanWorkDecision(r *WorkDecisionRow) []any {
	return []any{&r.EventID, &r.BusID, &r.Boundary, &r.Chat, &r.MsgID, &r.At, &r.Placed, &r.Applied, &r.Waiting, &r.How, &r.Reason, &r.Doc}
}

// WaitingDecision is the oldest applied decision since a moment that the model
// never answered.
func (t *WorkTx) WaitingDecision(since int64) (WorkDecisionRow, bool, error) {
	return workOne(t.q.QueryRow(`SELECT `+workDecisionCols+` FROM work_decisions
WHERE waiting = 1 AND applied = 1 AND at >= ? ORDER BY at, placed, event_id LIMIT 1`, since), scanWorkDecision)
}

// KeepDecision stores a late answer that is still to be carried out.
func (t *WorkTx) KeepDecision(eventID, doc string) error {
	_, err := t.q.Exec(`UPDATE work_decisions SET doc = ? WHERE event_id = ? AND waiting = 1`, doc, eventID)
	return err
}

// ReviseDecision ends a decision's wait: with the model's late answer in r.Doc
// and in the route log, or as it was. A line a person has marked stays.
func (t *WorkTx) ReviseDecision(r WorkDecisionRow, line WorkRouteRow) error {
	if _, err := t.q.Exec(`UPDATE work_decisions SET waiting = 0, how = ?, reason = ?, doc = ? WHERE event_id = ? AND waiting = 1`,
		r.How, r.Reason, r.Doc, r.EventID); err != nil {
		return err
	}
	_, err := t.q.Exec(`UPDATE work_routes SET chosen = ?, p = ?, how = ?, model = ? WHERE event_id = ? AND verdict = ''`,
		line.Chosen, line.P, line.How, line.Model, r.EventID)
	return err
}

// PutDecision stores a decision, or how applying it went. An applied one is
// never written over; the second return says whether this call wrote it.
func (t *WorkTx) PutDecision(r WorkDecisionRow) (bool, error) {
	was, ok, err := t.Decision(r.EventID)
	if err != nil || ok && was.Applied != 0 {
		return false, err
	}
	if !ok {
		_, err = t.q.Exec(`INSERT INTO work_decisions (`+workDecisionCols+`) VALUES (`+marks(12)+`)`,
			r.EventID, r.BusID, r.Boundary, r.Chat, r.MsgID, r.At, r.Placed, r.Applied, r.Waiting, r.How, r.Reason, r.Doc)
	} else {
		_, err = t.q.Exec(`UPDATE work_decisions SET boundary = ?, applied = ?, waiting = ?, how = ?, reason = ?, doc = ? WHERE event_id = ?`,
			r.Boundary, r.Applied, r.Waiting, r.How, r.Reason, r.Doc, r.EventID)
	}
	return err == nil, err
}

// WorkDecisionCount is how many events were decided one way for one reason.
type WorkDecisionCount struct {
	How, Reason string
	N           int
}

// DecisionCounts are the decisions about events since a moment, by outcome.
func (t *WorkTx) DecisionCounts(since int64) ([]WorkDecisionCount, error) {
	rows, err := t.q.Query(`SELECT how, reason, COUNT(*) FROM work_decisions WHERE applied = 1 AND at >= ?
GROUP BY how, reason ORDER BY how, reason`, since)
	return workRows(rows, err, func(c *WorkDecisionCount) []any { return []any{&c.How, &c.Reason, &c.N} })
}

// RoutedAs is the id a bus event was routed under, "" when it was not.
func (t *WorkTx) RoutedAs(busID string) (id string, err error) {
	err = t.q.QueryRow(`SELECT event_id FROM work_decisions WHERE bus_id = ? ORDER BY placed DESC, event_id LIMIT 1`, busID).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return id, err
}

// RoutedEvent is a routed event and the item it is on now.
type RoutedEvent struct {
	EventID, BusID, ItemID, Chat string
	At                           int64
}

const routedEvents = `SELECT d.event_id, d.bus_id, e.item_id, d.chat, d.at
FROM work_decisions d JOIN work_events e ON e.event_id = d.event_id WHERE `

func (t *WorkTx) routed(where, order string, limit int, args ...any) ([]RoutedEvent, error) {
	rows, err := t.q.Query(routedEvents+where+order+fmt.Sprintf(" LIMIT %d", limit), args...)
	return workRows(rows, err, func(r *RoutedEvent) []any {
		return []any{&r.EventID, &r.BusID, &r.ItemID, &r.Chat, &r.At}
	})
}

const newestRouted = ` ORDER BY d.at DESC, d.placed DESC, d.event_id DESC`

// RoutedIn are a chat's events up to a moment, newest first, without except.
func (t *WorkTx) RoutedIn(chat string, until int64, except string, limit int) ([]RoutedEvent, error) {
	return t.routed(`d.chat = ? AND d.at <= ? AND d.event_id <> ?`, newestRouted, limit, chat, until, except)
}

// RoutedMessage is the event a provider's message id arrived as in a chat.
func (t *WorkTx) RoutedMessage(chat, msgID string) (RoutedEvent, bool, error) {
	rows, err := t.routed(`d.chat = ? AND d.msg_id = ?`, newestRouted, 1, chat, msgID)
	if err != nil || len(rows) == 0 {
		return RoutedEvent{}, false, err
	}
	return rows[0], true, nil
}

// RoutedOn are an item's events up to a moment: the newest, or with oldest the
// first ones.
func (t *WorkTx) RoutedOn(item string, until int64, oldest bool, limit int) ([]RoutedEvent, error) {
	order := newestRouted
	if oldest {
		order = ` ORDER BY d.at, d.placed, d.event_id`
	}
	return t.routed(`e.item_id = ? AND d.at <= ?`, order, limit, item, until)
}

// RoutedOnIn is an item's newest event in one chat up to a moment, without
// except.
func (t *WorkTx) RoutedOnIn(item, chat string, until int64, except string) (RoutedEvent, bool, error) {
	rows, err := t.routed(`e.item_id = ? AND d.chat = ? AND d.at <= ? AND d.event_id <> ?`, newestRouted, 1, item, chat, until, except)
	if err != nil || len(rows) == 0 {
		return RoutedEvent{}, false, err
	}
	return rows[0], true, nil
}

// LogEventByID reads one event back from the log, while the log keeps it.
func (s *Store) LogEventByID(id string) (LogEvent, bool, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	rows, err := s.query(`SELECT seq, event_id, workspace, kind, agent_id, payload, meta, created_at
FROM event_log WHERE event_id = ?`, id)
	if err != nil {
		return LogEvent{}, false, err
	}
	defer rows.Close()
	if !rows.Next() {
		return LogEvent{}, false, rows.Err()
	}
	e, err := scanLogEvent(rows)
	return e, err == nil, err
}

// LoopRunStatus is how one loop run stands.
func (s *Store) LoopRunStatus(id string) (status string, found bool, err error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	err = s.queryRow(`SELECT status FROM loop_runs WHERE id = ?`, id).Scan(&status)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	return status, err == nil, err
}

// PurgeDecisions removes the decisions and route lines of events that went with
// their item, and those older than before of events that never had one.
func (t *WorkTx) PurgeDecisions(before int64, unrouted string) error {
	// Read first, so that it fails at once while another process writes.
	if _, err := t.DecisionCounts(before); err != nil {
		return err
	}
	if _, err := t.q.Exec(`DELETE FROM work_decisions WHERE (applied = 0 OR how = ?) AND at < ?`, unrouted, before); err != nil {
		return err
	}
	if _, err := t.q.Exec(`DELETE FROM work_decisions WHERE applied = 1 AND how <> ?
AND NOT EXISTS (SELECT 1 FROM work_events e WHERE e.event_id = work_decisions.event_id)`, unrouted); err != nil {
		return err
	}
	_, err := t.q.Exec(`DELETE FROM work_routes
WHERE NOT EXISTS (SELECT 1 FROM work_events e WHERE e.event_id = work_routes.event_id)`)
	return err
}
