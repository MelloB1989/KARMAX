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

// Clock is the database's time, which every process on it shares.
func (s *Store) Clock() (time.Time, error) {
	q := `SELECT CAST((julianday('now') - 2440587.5) * 86400000 AS INTEGER)`
	switch s.Kind() {
	case Postgres:
		q = `SELECT CAST(EXTRACT(EPOCH FROM clock_timestamp()) * 1000 AS BIGINT)`
	case MySQL:
		q = `SELECT CAST(UNIX_TIMESTAMP(NOW(6)) * 1000 AS SIGNED)`
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	var ms int64
	if err := s.queryRow(q).Scan(&ms); err != nil {
		return time.Time{}, err
	}
	return time.UnixMilli(ms), nil
}

// LeaveLaneLease gives up a hold; one that somebody else has since is theirs.
func (s *Store) LeaveLaneLease(owner string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.exec(`UPDATE lane_leases SET until_at = 0 WHERE owner = ?`, owner)
	return err
}

// LaneShadow is what lanes would have done with one event, beside what was
// done.
type LaneShadow struct {
	EventID, AgentID, Lane string
	// Turn is the turn it would have been in, with Size events.
	Turn string
	Size int
	// Arrived and RanAt are as they were, and Ran how long its own turn took.
	Arrived, RanAt time.Time
	Ran            time.Duration
	WouldStart     time.Time
}

// AddLaneShadow writes down what lanes would have done, and forgets what is
// older than before.
func (s *Store) AddLaneShadow(rows []LaneShadow, before time.Time) error {
	return s.laneTx(func(tx *Tx) error {
		for _, r := range rows {
			if _, err := tx.Exec(`
INSERT OR IGNORE INTO lane_shadow (event_id, agent_id, lane, turn, size, arrived_at, ran_at, ran_ms, would_start_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`, r.EventID, r.AgentID, r.Lane, r.Turn, r.Size, laneMillis(r.Arrived), laneMillis(r.RanAt),
				r.Ran.Milliseconds(), laneMillis(r.WouldStart)); err != nil {
				return err
			}
		}
		_, err := tx.Exec(`DELETE FROM lane_shadow WHERE arrived_at < ?`, laneMillis(before))
		return err
	})
}

// LaneShadows is what lanes would have done with an agent's events since a
// moment, in the order they arrived.
func (s *Store) LaneShadows(agentID string, since time.Time) ([]LaneShadow, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	rows, err := s.query(`
SELECT event_id, agent_id, lane, turn, size, arrived_at, ran_at, ran_ms, would_start_at FROM lane_shadow
WHERE agent_id = ? AND arrived_at >= ? ORDER BY arrived_at, event_id`, agentID, laneMillis(since))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []LaneShadow
	for rows.Next() {
		var r LaneShadow
		var arrived, ran, took, would int64
		if err := rows.Scan(&r.EventID, &r.AgentID, &r.Lane, &r.Turn, &r.Size, &arrived, &ran, &took, &would); err != nil {
			return nil, err
		}
		r.Arrived, r.RanAt, r.WouldStart = time.UnixMilli(arrived), time.UnixMilli(ran), time.UnixMilli(would)
		r.Ran = time.Duration(took) * time.Millisecond
		out = append(out, r)
	}
	return out, rows.Err()
}
