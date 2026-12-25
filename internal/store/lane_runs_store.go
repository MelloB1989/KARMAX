package store

import "time"

// TurnRun is a call of a tool that may act: whose it was, and when it ran.
// Ended is zero while it is open. Live: its process (Owner) holds its agent's
// lanes; an open call of a process that does not has ended, when is not known.
type TurnRun struct {
	ID, AgentID, Owner, BatchID string
	Started, Ended              time.Time
	Live                        bool
}

// BeginTurnRun writes down a call of a turn (or nobody) before it runs.
func (s *Store) BeginTurnRun(id, batchID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.exec(`INSERT INTO turn_runs (id, batch_id, started_at, ended_at) VALUES (?, ?, ?, 0)`, id, batchID, laneMillis(time.Time{}))
	return err
}

// RunIn notes the agent and the process a call runs in. A call with neither
// is never taken to be running (TurnRunsAt).
func (s *Store) RunIn(id, agentID, owner string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.exec(`UPDATE turn_runs SET agent_id = ?, owner = ? WHERE id = ?`, agentID, owner, id)
	return err
}

// EndTurnRun writes down that it is over.
func (s *Store) EndTurnRun(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.exec(`UPDATE turn_runs SET ended_at = ? WHERE id = ?`, laneMillis(time.Time{}), id)
	return err
}

// CloseDeadTurnRuns ends the calls an agent's lanes left open in another
// process, which has ended: at their start, the last that is known of them.
func (s *Store) CloseDeadTurnRuns(agentID, owner string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.exec(`UPDATE turn_runs SET ended_at = started_at WHERE agent_id = ? AND owner <> ? AND ended_at = 0`, agentID, owner)
	return err
}

// TurnRuns is every call that ran at or after since, or is open.
func (s *Store) TurnRuns(since time.Time) ([]TurnRun, error) {
	return s.TurnRunsAt(since, time.Time{})
}

// TurnRunsAt is TurnRuns, with whether each open one's process holds its
// agent's lanes at leaseNow (the time leases go by).
func (s *Store) TurnRunsAt(since, leaseNow time.Time) ([]TurnRun, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	rows, err := s.query(`SELECT r.id, r.agent_id, r.owner, r.batch_id, r.started_at, r.ended_at,
	CASE WHEN r.owner <> '' AND k.owner = r.owner AND k.until_at > ? THEN 1 ELSE 0 END
FROM turn_runs r LEFT JOIN lane_leases k ON k.agent_id = r.agent_id
WHERE r.ended_at = 0 OR r.ended_at >= ?`, laneMillis(leaseNow), laneMillis(since))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []TurnRun
	for rows.Next() {
		var r TurnRun
		var at, end, live int64
		if err := rows.Scan(&r.ID, &r.AgentID, &r.Owner, &r.BatchID, &at, &end, &live); err != nil {
			return nil, err
		}
		r.Started, r.Live = time.UnixMilli(at), live == 1
		if end != 0 {
			r.Ended = time.UnixMilli(end)
		}
		out = append(out, r)
	}
	return out, rows.Err()
}
