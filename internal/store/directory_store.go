package store

import "database/sql"

// Slack user -> org member. An agent acting for an employee has to be able to
// name that employee, or the audit trail says only "the agent did it".

// Member maps one external identity (a Slack user, a Jira reporter, a GitHub
// login) onto an org member.
type Member struct{ ExternalKind, ExternalID, Member, Org, Name string }

// MapMember records or updates an external identity's mapping.
func (s *Store) MapMember(m Member) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.exec(`
INSERT INTO directory (external_kind, external_id, member, org, name, updated_at)
VALUES (?, ?, ?, ?, ?, datetime('now'))
ON CONFLICT(external_kind, external_id) DO UPDATE SET
  member = excluded.member, org = excluded.org, name = excluded.name, updated_at = excluded.updated_at`,
		m.ExternalKind, m.ExternalID, m.Member, m.Org, m.Name)
	return err
}

// MemberByExternal looks up the org member behind one external identity.
func (s *Store) MemberByExternal(kind, id string) (Member, bool, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	var m Member
	err := s.queryRow(`
SELECT external_kind, external_id, member, org, name FROM directory WHERE external_kind = ? AND external_id = ?`,
		kind, id).Scan(&m.ExternalKind, &m.ExternalID, &m.Member, &m.Org, &m.Name)
	if err == sql.ErrNoRows {
		return Member{}, false, nil
	}
	if err != nil {
		return Member{}, false, err
	}
	return m, true, nil
}

// ListDirectory returns every mapping of one external kind, or every mapping
// when kind is empty.
func (s *Store) ListDirectory(kind string) ([]Member, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	q := `SELECT external_kind, external_id, member, org, name FROM directory`
	var args []any
	if kind != "" {
		q += ` WHERE external_kind = ?`
		args = append(args, kind)
	}
	q += ` ORDER BY external_kind, external_id`

	rows, err := s.query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []Member
	for rows.Next() {
		var m Member
		if err := rows.Scan(&m.ExternalKind, &m.ExternalID, &m.Member, &m.Org, &m.Name); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// Directory returns every mapping, so an operator can see who the agent is
// able to act as — and, more often, who it is not.
func (s *Store) Directory() ([]Member, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	rows, err := s.query(`
SELECT external_kind, external_id, member, org, name FROM directory
ORDER BY external_kind, member`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []Member
	for rows.Next() {
		var m Member
		if err := rows.Scan(&m.ExternalKind, &m.ExternalID, &m.Member, &m.Org, &m.Name); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// UnmapMember drops one identity mapping. Removing access to act as somebody
// has to be as easy as granting it.
func (s *Store) UnmapMember(kind, id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.exec(`DELETE FROM directory WHERE external_kind = ? AND external_id = ?`, kind, id)
	return err
}

// MemberKeys is every member anything here knows: of an org, of the directory
// and of the people.
func (s *Store) MemberKeys() ([]string, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	rows, err := s.query(`
SELECT member FROM org_members WHERE member <> ''
UNION SELECT member FROM directory WHERE member <> ''
UNION SELECT member FROM people WHERE member IS NOT NULL AND member <> ''`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []string
	for rows.Next() {
		var m string
		if err := rows.Scan(&m); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}
