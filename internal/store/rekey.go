package store

import (
	"database/sql"
	"errors"
	"time"
)

// rekeyNames brings the folded names already stored up to date with AliasKey,
// from the names kept beside them as they were given. It changes no slug and no
// id. A name whose new key the same subject has already is dropped as a double;
// of two unresolved rows that become one, the sightings are added up.
// The people tables must be there.
func (s *Store) rekeyNames() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	type stale struct {
		typ, id, was, name, path string
		seen                     int
		at                       time.Time
	}
	find := func(q string, into func(r *stale) []any) (out []stale, err error) {
		rows, err := s.query(q)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		for rows.Next() {
			var r stale
			if err := rows.Scan(into(&r)...); err != nil {
				return nil, err
			}
			if key := AliasKey(r.name); key != "" && key != r.was {
				out = append(out, r)
			}
		}
		return out, rows.Err()
	}
	aliases, err := find(`SELECT type, id, alias_key, alias FROM subject_aliases`,
		func(r *stale) []any { return []any{&r.typ, &r.id, &r.was, &r.name} })
	if err != nil {
		return err
	}
	unresolved, err := find(`SELECT type, name_key, name, seen, last_path, last_at FROM subject_unresolved`,
		func(r *stale) []any { return []any{&r.typ, &r.was, &r.name, &r.seen, &r.path, &r.at} })
	if err != nil || len(aliases)+len(unresolved) == 0 {
		return err
	}
	tx, err := s.begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	// Every old key goes before a new one is written: one name's new key may be
	// another's old one.
	for _, r := range aliases {
		if _, err := tx.Exec(`DELETE FROM subject_aliases WHERE type = ? AND id = ? AND alias_key = ?`, r.typ, r.id, r.was); err != nil {
			return err
		}
	}
	for _, r := range aliases {
		if _, err := tx.Exec(insertAlias, r.typ, r.id, AliasKey(r.name), r.name); err != nil {
			return err
		}
	}
	for _, r := range unresolved {
		if _, err := tx.Exec(`DELETE FROM subject_unresolved WHERE type = ? AND name_key = ?`, r.typ, r.was); err != nil {
			return err
		}
	}
	for _, r := range unresolved {
		key := AliasKey(r.name)
		var at time.Time
		err := tx.QueryRow(`SELECT last_at FROM subject_unresolved WHERE type = ? AND name_key = ?`, r.typ, key).Scan(&at)
		switch {
		case errors.Is(err, sql.ErrNoRows):
			_, err = tx.Exec(`INSERT INTO subject_unresolved (type, name_key, name, seen, last_path, last_at) VALUES (?, ?, ?, ?, ?, ?)`,
				r.typ, key, r.name, r.seen, r.path, r.at)
		case err == nil && r.at.After(at):
			_, err = tx.Exec(`UPDATE subject_unresolved SET seen = seen + ?, name = ?, last_path = ?, last_at = ? WHERE type = ? AND name_key = ?`,
				r.seen, r.name, r.path, r.at, r.typ, key)
		case err == nil:
			_, err = tx.Exec(`UPDATE subject_unresolved SET seen = seen + ? WHERE type = ? AND name_key = ?`, r.seen, r.typ, key)
		}
		if err != nil {
			return err
		}
	}
	return tx.Commit()
}
