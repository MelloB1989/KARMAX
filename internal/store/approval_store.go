package store

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"fmt"
	"strings"
	"time"

	"github.com/MelloB1989/karmax/internal/withheld"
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

// What became of an agreed action. A yes and RunAgreed are written at once.
const (
	RunAgreed  = "agreed"  // not begun: it is begun after a restart
	RunRunning = "running" // begun, and not known to have ended
	RunDone    = "done"
	RunFailed  = "failed"
	RunUnknown = "unknown" // KARMAX stopped meanwhile: it is not begun again
)

// Where a proposal was raised.
const (
	RaisedOwn  = "own"  // by KARMAX by itself, or in the operator's own chat
	RaisedChat = "chat" // in a chat with somebody else in it
)

// ProposalsDecidedWithin are the approvals decided within that time, newest
// first.
func (s *Store) ProposalsDecidedWithin(within time.Duration, limit int) ([]StoredProposal, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	rows, err := s.query(`SELECT `+proposalCols+` FROM proposals WHERE status <> 'pending' AND decided_at >= datetime('now', ?) ORDER BY decided_at DESC LIMIT ?`,
		fmt.Sprintf("-%d seconds", int(within.Seconds())), limit)
	if err != nil {
		return nil, err
	}
	return scanProposals(rows)
}

// Hash stands for the exact text of a proposal.
func (p StoredProposal) Hash() string { return p.hashWith(p.ProposedAction) }

func (p StoredProposal) hashWith(action string) string {
	h := sha256.New()
	for _, part := range []string{p.ID, p.Title, p.Summary, action} {
		fmt.Fprintf(h, "%d:%s", len(part), part)
	}
	return hex.EncodeToString(h.Sum(nil))
}

// Agreed is the action that was agreed to, and whether it is that still, byte
// for byte.
func (p StoredProposal) Agreed() (action string, same bool) {
	action = p.ProposedAction
	if p.RunAction != "" {
		action = p.RunAction
	}
	return action, p.AgreedHash != "" && p.hashWith(action) == p.AgreedHash
}

// AgreeProposal records a yes to exactly the text in p, with edit in place of
// its action if there is one, and that it is still to be done. It reports false
// when p no longer waits or its text is another now.
func (s *Store) AgreeProposal(p StoredProposal, edit, note, by string) (bool, error) {
	action := p.ProposedAction
	if edit != "" {
		action = edit
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	res, err := s.exec(`
UPDATE proposals SET status = 'approved', decision_note = ?, decided_by = ?, decided_at = datetime('now'),
	run_state = 'agreed', run_action = ?, agreed_hash = ?
WHERE id = ? AND status = 'pending' AND title = ? AND COALESCE(summary,'') = ? AND COALESCE(proposed_action,'') = ?`,
		note, by, edit, p.hashWith(action), p.ID, p.Title, p.Summary, p.ProposedAction)
	return changedOne(res, err)
}

// MoveRun takes an agreed action from one state to the next, and reports
// whether this call did.
func (s *Store) MoveRun(id, from, to, result string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return changedOne(s.exec(`UPDATE proposals SET run_state = ?, result = ? WHERE id = ? AND status = 'approved' AND run_state = ?`, to, result, id, from))
}

// ReopenProposal has an agreed action that was not begun wait for an answer
// again.
func (s *Store) ReopenProposal(id string) (bool, error) {
	s.mu.Lock()
	won, err := changedOne(s.exec(`
UPDATE proposals SET status = 'pending', decision_note = '', decided_by = '', decided_at = NULL, run_state = '', run_action = '', agreed_hash = ''
WHERE id = ? AND status = 'approved' AND run_state = 'agreed'`, id))
	s.mu.Unlock()
	if won {
		// It may have been on no list for long enough to be drawn past.
		if p, err := s.GetProposal(id); err == nil && p != nil {
			withheld.Listed(p.Title, p.Summary, p.ProposedAction, p.Floor)
		}
	}
	return won, err
}

// WithdrawProposal takes back a pending approval, for the conversation that
// raised it.
func (s *Store) WithdrawProposal(id, by string) (bool, error) {
	if by == "" {
		return false, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return changedOne(s.exec(`
UPDATE proposals SET status = 'withdrawn', decided_by = 'who asked for it', decided_at = datetime('now')
WHERE id = ? AND status = 'pending' AND raised_by = ?`, id, by))
}

// ProposalsRunning are the approvals whose action is in state.
func (s *Store) ProposalsRunning(state string) ([]StoredProposal, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	rows, err := s.query(`SELECT `+proposalCols+` FROM proposals WHERE status = 'approved' AND run_state = ? ORDER BY decided_at`, state)
	if err != nil {
		return nil, err
	}
	return scanProposals(rows)
}

func changedOne(res sql.Result, err error) (bool, error) {
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

// SentBetween is every message sent in that time, both ends included, oldest
// first. Messages are dated in whole seconds.
func (s *Store) SentBetween(from, to time.Time) ([]StoredChannelMessage, error) {
	return s.messagesBetween("outbound", from, to)
}

// ReceivedBetween is SentBetween for the messages that came in.
func (s *Store) ReceivedBetween(from, to time.Time) ([]StoredChannelMessage, error) {
	return s.messagesBetween("inbound", from, to)
}

func (s *Store) messagesBetween(direction string, from, to time.Time) ([]StoredChannelMessage, error) {
	from, to = from.UTC().Truncate(time.Second), to.UTC().Truncate(time.Second)
	s.mu.RLock()
	defer s.mu.RUnlock()
	// A second more at each end: how a time is compared with a date that was
	// written as text is the driver's.
	rows, err := s.query(`SELECT channel_id, channel_type, sender_id, content, metadata, created_at FROM channel_messages
WHERE direction = ? AND created_at >= ? AND created_at <= ? ORDER BY created_at`, direction, from.Add(-time.Second), to.Add(time.Second))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []StoredChannelMessage
	for rows.Next() {
		var m StoredChannelMessage
		if err := rows.Scan(&m.ChannelID, &m.ChannelType, &m.SenderID, &m.Content, &m.Metadata, &m.CreatedAt); err != nil {
			return nil, err
		}
		if at := m.CreatedAt.Truncate(time.Second); !at.Before(from) && !at.After(to) {
			out = append(out, m)
		}
	}
	return out, rows.Err()
}
