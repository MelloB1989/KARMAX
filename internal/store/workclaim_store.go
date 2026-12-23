package store

import (
	"database/sql"
	"errors"
	"fmt"
)

// WorkDeliveryRow is one thing an owner is to be told. ToKind is empty when it
// is for whoever owns the item at the time. Times are Unix seconds.
type WorkDeliveryRow struct {
	ID, ItemID, EventID, ToKind, ToSession, State string
	Tries                                         int
	Made, Due                                     int64
	Doc                                           string
}

const workDeliveryCols = `id, item_id, event_id, to_kind, to_session, state, tries, made, due, doc`

func scanWorkDelivery(r *WorkDeliveryRow) []any {
	return []any{&r.ID, &r.ItemID, &r.EventID, &r.ToKind, &r.ToSession, &r.State, &r.Tries, &r.Made, &r.Due, &r.Doc}
}

func (t *WorkTx) Delivery(id string) (WorkDeliveryRow, bool, error) {
	return workOne(t.q.QueryRow(`SELECT `+workDeliveryCols+` FROM work_deliveries WHERE id = ?`, id), scanWorkDelivery)
}

// PutDelivery stores a new delivery; the return says whether it was new.
func (t *WorkTx) PutDelivery(r WorkDeliveryRow) (bool, error) {
	_, there, err := t.Delivery(r.ID)
	if err != nil || there {
		return false, err
	}
	_, err = t.q.Exec(`INSERT INTO work_deliveries (`+workDeliveryCols+`) VALUES (`+marks(10)+`)`,
		r.ID, r.ItemID, r.EventID, r.ToKind, r.ToSession, r.State, r.Tries, r.Made, r.Due, r.Doc)
	return err == nil, err
}

// MoveDelivery writes r if the delivery still is as was, and says whether it did.
func (t *WorkTx) MoveDelivery(was, r WorkDeliveryRow) (bool, error) {
	now, there, err := t.Delivery(r.ID)
	if err != nil || !there || now.State != was.State || now.Tries != was.Tries || now.Due != was.Due {
		return false, err
	}
	_, err = t.q.Exec(`UPDATE work_deliveries SET to_kind = ?, to_session = ?, state = ?, tries = ?, due = ?, doc = ? WHERE id = ?`,
		r.ToKind, r.ToSession, r.State, r.Tries, r.Due, r.Doc, r.ID)
	return err == nil, err
}

// Deliveries are those in a state that are due, oldest first.
func (t *WorkTx) Deliveries(state string, due int64, limit int) ([]WorkDeliveryRow, error) {
	rows, err := t.q.Query(`SELECT `+workDeliveryCols+` FROM work_deliveries WHERE state = ? AND due <= ?
ORDER BY made, id`+fmt.Sprintf(" LIMIT %d", limit), state, due)
	return workRows(rows, err, scanWorkDelivery)
}

// PurgeDeliveries removes what was settled before a moment.
func (t *WorkTx) PurgeDeliveries(state string, before int64) error {
	_, err := t.q.Exec(`DELETE FROM work_deliveries WHERE state = ? AND due < ?`, state, before)
	return err
}

// LoopRunName is the loop a run was of, and the run's status.
func (s *Store) LoopRunName(id string) (loop, status string, found bool, err error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	err = s.queryRow(`SELECT loop, status FROM loop_runs WHERE id = ?`, id).Scan(&loop, &status)
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", false, nil
	}
	return loop, status, err == nil, err
}
