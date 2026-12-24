package store

import (
	"database/sql"
	"errors"
	"time"
)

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

// LaneLease is a process's hold on an agent's lanes. Owner is one start of
// the agent, Process the process it is in.
type LaneLease struct {
	AgentID, Owner, Process, Host string
	PID                           int
	Until                         time.Time
}

// LaneLeaseOf is the hold on an agent's lanes, if anybody ever had one.
func (s *Store) LaneLeaseOf(agentID string) (l LaneLease, ok bool, err error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	var until int64
	err = s.queryRow(`SELECT agent_id, owner, process, host, pid, until_at FROM lane_leases WHERE agent_id = ?`, agentID).
		Scan(&l.AgentID, &l.Owner, &l.Process, &l.Host, &l.PID, &until)
	if errors.Is(err, sql.ErrNoRows) {
		return l, false, nil
	}
	l.Until = time.UnixMilli(until)
	return l, err == nil, err
}

// TakeLaneLease takes or keeps the hold on an agent's lanes: a free one, one
// that ran out, one of the same process, or that of dead, an owner known to be
// gone. When another has it, held is false and by is that other's.
func (s *Store) TakeLaneLease(l LaneLease, now time.Time, dead string) (held bool, by LaneLease, err error) {
	err = func() error {
		s.mu.Lock()
		defer s.mu.Unlock()
		if _, err := s.exec(`INSERT OR IGNORE INTO lane_leases (agent_id) VALUES (?)`, l.AgentID); err != nil {
			return err
		}
		// One statement, so of two processes that try at once one finds it taken.
		res, err := s.exec(`UPDATE lane_leases SET owner = ?, process = ?, host = ?, pid = ?, until_at = ?
WHERE agent_id = ? AND (until_at <= ? OR process = ? OR (owner <> '' AND owner = ?))`,
			l.Owner, l.Process, l.Host, l.PID, laneMillis(l.Until), l.AgentID, laneMillis(now), l.Process, dead)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		held = n > 0
		return err
	}()
	if err != nil {
		return false, by, err
	}
	// Asked back: MySQL counts no row for an update that changes nothing.
	by, _, err = s.LaneLeaseOf(l.AgentID)
	return held || by.Owner == l.Owner, by, err
}

// LeaveLaneLease gives up a hold; one that somebody else has since is theirs.
func (s *Store) LeaveLaneLease(owner string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.exec(`UPDATE lane_leases SET until_at = 0 WHERE owner = ?`, owner)
	return err
}
