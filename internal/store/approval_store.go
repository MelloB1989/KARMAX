package store

import (
	"strings"
	"time"
)

// OpenProposals are the approvals that waited when a message was written at at,
// newest first: raised by then, and undecided still or since decided by one of
// by, which that same message may have done.
func (s *Store) OpenProposals(at time.Time, by ...string) ([]StoredProposal, error) {
	q := `SELECT ` + proposalCols + ` FROM proposals WHERE created_at <= ? AND (status = 'pending'`
	args := []any{at}
	for _, who := range by {
		// Decisions are dated in whole seconds.
		q += ` OR decided_by = ? AND decided_at >= ?`
		args = append(args, who, at.Add(-time.Second).Truncate(time.Second))
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	rows, err := s.query(q+`) ORDER BY created_at DESC`, args...)
	if err != nil {
		return nil, err
	}
	return scanProposals(rows)
}

// NamedFloor is the hard-floor rule a proposal's raiser named, "" for none.
func (p StoredProposal) NamedFloor() string {
	rule, named := strings.CutPrefix(p.Floor, floorRulePrefix)
	if !named {
		return ""
	}
	return rule
}
