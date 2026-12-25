package store

import "time"

// TurnRun is a call of a tool that may act: whose it was, and when it ran.
// Ended is zero while it runs, and stays so when its process died in it.
type TurnRun struct {
	ID, BatchID    string
	Started, Ended time.Time
}

// BeginTurnRun writes down a call before it runs.
func (s *Store) BeginTurnRun(id, batchID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.exec(`INSERT INTO turn_runs (id, batch_id, started_at, ended_at) VALUES (?, ?, ?, 0)`, id, batchID, laneMillis(time.Time{}))
	return err
}

// EndTurnRun writes down that it is over.
func (s *Store) EndTurnRun(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.exec(`UPDATE turn_runs SET ended_at = ? WHERE id = ?`, laneMillis(time.Time{}), id)
	return err
}

// TurnRuns is every call that ran at or after a time, or still runs.
func (s *Store) TurnRuns(since time.Time) ([]TurnRun, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	rows, err := s.query(`SELECT id, batch_id, started_at, ended_at FROM turn_runs WHERE ended_at = 0 OR ended_at >= ?`, laneMillis(since))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []TurnRun
	for rows.Next() {
		var r TurnRun
		var at, end int64
		if err := rows.Scan(&r.ID, &r.BatchID, &at, &end); err != nil {
			return nil, err
		}
		r.Started = time.UnixMilli(at)
		if end != 0 {
			r.Ended = time.UnixMilli(end)
		}
		out = append(out, r)
	}
	return out, rows.Err()
}
