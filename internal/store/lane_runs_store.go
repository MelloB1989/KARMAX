package store

import "time"

// TurnRun is a call of a tool that may act: whose it was, and when it ran.
// Ended is zero while it runs.
type TurnRun struct {
	ID, AgentID, Owner, BatchID string
	Started, Ended              time.Time
}

// BeginTurnRun writes down a call before it runs: of which turn, in which
// agent's lanes, held by which process (its lane_leases owner).
func (s *Store) BeginTurnRun(r TurnRun) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.exec(`INSERT INTO turn_runs (id, agent_id, owner, batch_id, started_at, ended_at) VALUES (?, ?, ?, ?, ?, 0)`,
		r.ID, r.AgentID, r.Owner, r.BatchID, laneMillis(r.Started))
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

// TurnRuns is every call that ran at or after since. One still open runs only
// while its process holds its agent's lanes at leaseNow (the time leases go
// by); one of a process that does not, or no longer does, is taken to have
// ended as it started.
func (s *Store) TurnRuns(since, leaseNow time.Time) ([]TurnRun, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	rows, err := s.query(`SELECT r.id, r.agent_id, r.owner, r.batch_id, r.started_at,
	CASE WHEN r.ended_at <> 0 THEN r.ended_at
	     WHEN k.owner = r.owner AND k.until_at > ? THEN 0
	     ELSE r.started_at END
FROM turn_runs r LEFT JOIN lane_leases k ON k.agent_id = r.agent_id
WHERE r.ended_at = 0 OR r.ended_at >= ?`, laneMillis(leaseNow), laneMillis(since))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []TurnRun
	for rows.Next() {
		var r TurnRun
		var at, end int64
		if err := rows.Scan(&r.ID, &r.AgentID, &r.Owner, &r.BatchID, &at, &end); err != nil {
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
