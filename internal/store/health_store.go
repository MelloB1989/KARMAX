package store

import (
	"sort"
	"strings"
	"time"
)

// What went wrong lately, for `karmax status` and whatever checks KARMAX.

// FailureCount is how often one source failed, and how it last did.
type FailureCount struct {
	Name      string    `json:"name"`
	Count     int       `json:"count"`
	LastError string    `json:"last_error,omitempty"`
	LastAt    time.Time `json:"last_at"`
}

// LoopFailuresSince counts failed runs by loop, recipes included.
func (s *Store) LoopFailuresSince(since time.Time) ([]FailureCount, error) {
	return s.failures(`SELECT loop, COALESCE(error,''), finished_at FROM loop_runs
WHERE status IN ('failed', 'dead') AND finished_at >= ? ORDER BY finished_at DESC`, since)
}

// TurnFailuresSince counts failed agent turns by agent.
func (s *Store) TurnFailuresSince(since time.Time) ([]FailureCount, error) {
	return s.failures(`SELECT agent_id, COALESCE(error,''), finished_at FROM agent_turns
WHERE status IN ('failed', 'dead') AND finished_at >= ? ORDER BY finished_at DESC`, since)
}

// DeadLettersSince counts events a subscriber gave up on, by subscriber.
func (s *Store) DeadLettersSince(since time.Time) ([]FailureCount, error) {
	return s.failures(`SELECT subscriber, COALESCE(last_error,''), created_at FROM event_dead_letters
WHERE created_at >= ? ORDER BY created_at DESC`, since)
}

// failures groups rows of (name, error, time), newest first, by name.
func (s *Store) failures(query string, since time.Time) ([]FailureCount, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	rows, err := s.query(query, since)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	index := map[string]int{}
	out := []FailureCount{}
	for rows.Next() {
		var f FailureCount
		if err := rows.Scan(&f.Name, &f.LastError, &f.LastAt); err != nil {
			return nil, err
		}
		i, seen := index[f.Name]
		if !seen {
			i = len(out)
			index[f.Name] = i
			out = append(out, f)
		}
		out[i].Count++
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Count > out[j].Count })
	return out, rows.Err()
}

// ProposalsByAge lists proposals oldest first, with how many match in all. An
// empty status is any; a zero before or after is no bound.
func (s *Store) ProposalsByAge(status string, before, after time.Time, limit int) ([]StoredProposal, int, error) {
	var where []string
	var args []any
	add := func(cond string, arg any) { where, args = append(where, cond), append(args, arg) }
	if status != "" {
		add("status = ?", status)
	}
	if !before.IsZero() {
		add("created_at <= ?", before)
	}
	if !after.IsZero() {
		add("created_at >= ?", after)
	}
	cond := ""
	if len(where) > 0 {
		cond = " WHERE " + strings.Join(where, " AND ")
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	var total int
	if err := s.queryRow(`SELECT COUNT(*) FROM proposals`+cond, args...).Scan(&total); err != nil {
		return nil, 0, err
	}
	rows, err := s.query(`SELECT `+proposalCols+` FROM proposals`+cond+` ORDER BY created_at LIMIT ?`, append(args, limit)...)
	if err != nil {
		return nil, 0, err
	}
	out, err := scanProposals(rows)
	return out, total, err
}
