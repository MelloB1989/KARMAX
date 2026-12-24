package store

import "time"

// LaneState is what an agent's lanes had written down with SetLaneState.
func (s *Store) LaneState(agentID string) (map[string]string, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	rows, err := s.query(`SELECT name, value FROM lane_state WHERE agent_id = ?`, agentID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var k, v string
		if err := rows.Scan(&k, &v); err != nil {
			return nil, err
		}
		out[k] = v
	}
	return out, rows.Err()
}

// SetLaneState writes one thing down for an agent's lanes; "" forgets it.
func (s *Store) SetLaneState(agentID, name, value string) error {
	return s.laneTx(func(tx *Tx) error {
		if _, err := tx.Exec(`DELETE FROM lane_state WHERE agent_id = ? AND name = ?`, agentID, name); err != nil || value == "" {
			return err
		}
		_, err := tx.Exec(`INSERT INTO lane_state (agent_id, name, value, updated_at) VALUES (?, ?, ?, ?)`,
			agentID, name, value, laneMillis(time.Time{}))
		return err
	})
}
