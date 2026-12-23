package store

import (
	"database/sql"
	"fmt"
	"net/url"
	"strings"
	"time"
)

// Rows for internal/selfcare, which owns what is in them, and what it reads.

type SelfcareRow struct {
	Kind, ID string
	At       int64
	Doc      string
}

// SaveSelfcare writes every row or none.
func (s *Store) SaveSelfcare(rows ...SelfcareRow) error {
	if len(rows) == 0 {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	tx, err := s.begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, r := range rows {
		if _, err := tx.Exec(`
INSERT INTO selfcare_rows (kind, id, at, doc) VALUES (?, ?, ?, ?)
ON CONFLICT(kind, id) DO UPDATE SET at = excluded.at, doc = excluded.doc`, r.Kind, r.ID, r.At, r.Doc); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// DeleteSelfcare removes rows of one kind.
func (s *Store) DeleteSelfcare(kind string, ids ...string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, id := range ids {
		if _, err := s.exec(`DELETE FROM selfcare_rows WHERE kind = ? AND id = ?`, kind, id); err != nil {
			return err
		}
	}
	return nil
}

// SelfcareRows returns every row of one kind, oldest first.
func (s *Store) SelfcareRows(kind string) ([]SelfcareRow, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	rows, err := s.query(`SELECT kind, id, at, doc FROM selfcare_rows WHERE kind = ? ORDER BY at, id`, kind)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []SelfcareRow
	for rows.Next() {
		var r SelfcareRow
		if err := rows.Scan(&r.Kind, &r.ID, &r.At, &r.Doc); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// PathOutcome is one attempt at something that worked or failed.
type PathOutcome struct {
	Name, Error string
	OK          bool
	At, Began   time.Time
}

// RunOutcomes are the loop runs that ended in [from, to), oldest first. A run
// that was parked or cut off is neither good nor bad.
func (s *Store) RunOutcomes(from, to time.Time) ([]PathOutcome, error) {
	return s.outcomes(`SELECT loop, COALESCE(error,''), status, finished_at, started_at FROM loop_runs
WHERE status IN ('ok', 'failed', 'dead') AND finished_at >= ? AND finished_at < ? ORDER BY finished_at`, from, to)
}

// TurnOutcomes are the agent turns that ended in [from, to), oldest first.
func (s *Store) TurnOutcomes(from, to time.Time) ([]PathOutcome, error) {
	return s.outcomes(`SELECT agent_id, COALESCE(error,''), status, finished_at, started_at FROM agent_turns
WHERE status IN ('ok', 'failed', 'dead') AND finished_at >= ? AND finished_at < ? ORDER BY finished_at`, from, to)
}

// DeliveryOutcomes are the events given up on in [from, to), named
// "subscriber/kind", and the later events of that kind the same subscriber got
// past, which is what shows it works again.
func (s *Store) DeliveryOutcomes(from, to time.Time) ([]PathOutcome, error) {
	bad, err := s.outcomes(`SELECT subscriber, COALESCE(last_error,''), kind, created_at, created_at FROM event_dead_letters
WHERE created_at >= ? AND created_at < ? ORDER BY created_at`, from, to)
	if err != nil {
		return nil, err
	}
	for i := range bad {
		bad[i].OK = false
	}
	good, err := s.outcomes(`SELECT d.subscriber, '', e.kind, e.created_at, e.created_at
FROM (SELECT DISTINCT subscriber, kind FROM event_dead_letters) d
JOIN event_offsets o ON o.subscriber = d.subscriber
JOIN event_log e ON e.workspace = o.workspace AND e.kind = d.kind AND e.seq <= o.seq
WHERE e.created_at >= ? AND e.created_at < ?
  AND NOT EXISTS (SELECT 1 FROM event_dead_letters x WHERE x.subscriber = d.subscriber AND x.event_id = e.event_id)
ORDER BY e.created_at`, from, to)
	if err != nil {
		return nil, err
	}
	for i := range good {
		good[i].OK = true
	}
	return append(bad, good...), nil
}

// outcomes reads the rows of a window. They are (name, error, status, ended,
// began); a status that is an event kind becomes part of the name.
func (s *Store) outcomes(query string, from, to time.Time) ([]PathOutcome, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	rows, err := s.query(query, from, to)
	return scanOutcomes(rows, err)
}

func scanOutcomes(rows *sql.Rows, err error) ([]PathOutcome, error) {
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []PathOutcome
	for rows.Next() {
		var o PathOutcome
		var status string
		if err := rows.Scan(&o.Name, &o.Error, &status, &o.At, &o.Began); err != nil {
			return nil, err
		}
		switch status {
		case "ok":
			o.OK = true
		case "failed", "dead":
		default:
			o.Name += "/" + status
		}
		out = append(out, o)
	}
	return out, rows.Err()
}

// CopySQLite writes a consistent copy of the database at dsn, which may be in
// use, to the file dst. The source is opened read only.
func CopySQLite(dsn, dst string) error {
	target, err := ParseDSN(dsn)
	if err != nil {
		return err
	}
	if target.Kind != SQLite {
		return fmt.Errorf("only an SQLite database can be copied to a file, not %s", target.Kind)
	}
	path, _, _ := strings.Cut(strings.TrimPrefix(target.Conn, "file:"), "?")
	db, err := sql.Open(target.Driver, "file:"+(&url.URL{Path: path}).EscapedPath()+"?mode=ro&_busy_timeout=5000")
	if err != nil {
		return err
	}
	defer db.Close()
	if _, err := db.Exec(`VACUUM INTO ?`, dst); err != nil {
		return fmt.Errorf("copy the database: %w", err)
	}
	return nil
}

// FirstRuns are the first runs of a loop that started after since and ended,
// well or badly, in the order they started. Those whose error contains except
// are left out.
func (s *Store) FirstRuns(loop string, since time.Time, except string, limit int) ([]PathOutcome, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	rows, err := s.query(`SELECT loop, COALESCE(error,''), status, finished_at, started_at FROM loop_runs
WHERE loop = ? AND started_at > ? AND status IN ('ok', 'failed', 'dead') AND finished_at IS NOT NULL
AND COALESCE(error,'') NOT LIKE ? ORDER BY started_at LIMIT ?`, loop, since, "%"+except+"%", limit)
	return scanOutcomes(rows, err)
}
