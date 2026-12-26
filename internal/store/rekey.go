package store

// rekeyNames brings the folded names already stored up to date with AliasKey,
// from the names kept beside them as they were given. It changes no slug and no
// id. A row whose new key the same subject has already is dropped as a double.
// The people tables must be there.
func (s *Store) rekeyNames() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	type stale struct{ typ, id, was, name string }
	find := func(q string) (out []stale, err error) {
		rows, err := s.query(q)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		for rows.Next() {
			var r stale
			if err := rows.Scan(&r.typ, &r.id, &r.was, &r.name); err != nil {
				return nil, err
			}
			if key := AliasKey(r.name); key != "" && key != r.was {
				out = append(out, r)
			}
		}
		return out, rows.Err()
	}
	aliases, err := find(`SELECT type, id, alias_key, alias FROM subject_aliases`)
	if err != nil {
		return err
	}
	unresolved, err := find(`SELECT type, '', name_key, name FROM subject_unresolved`)
	if err != nil || len(aliases)+len(unresolved) == 0 {
		return err
	}
	tx, err := s.begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	for _, r := range aliases {
		var n int
		if err := tx.QueryRow(`SELECT COUNT(*) FROM subject_aliases WHERE type = ? AND id = ? AND alias_key = ?`, r.typ, r.id, AliasKey(r.name)).Scan(&n); err != nil {
			return err
		}
		if n > 0 {
			_, err = tx.Exec(`DELETE FROM subject_aliases WHERE type = ? AND id = ? AND alias_key = ?`, r.typ, r.id, r.was)
		} else {
			_, err = tx.Exec(`UPDATE subject_aliases SET alias_key = ? WHERE type = ? AND id = ? AND alias_key = ?`, AliasKey(r.name), r.typ, r.id, r.was)
		}
		if err != nil {
			return err
		}
	}
	for _, r := range unresolved {
		var n int
		if err := tx.QueryRow(`SELECT COUNT(*) FROM subject_unresolved WHERE type = ? AND name_key = ?`, r.typ, AliasKey(r.name)).Scan(&n); err != nil {
			return err
		}
		if n > 0 {
			_, err = tx.Exec(`DELETE FROM subject_unresolved WHERE type = ? AND name_key = ?`, r.typ, r.was)
		} else {
			_, err = tx.Exec(`UPDATE subject_unresolved SET name_key = ? WHERE type = ? AND name_key = ?`, AliasKey(r.name), r.typ, r.was)
		}
		if err != nil {
			return err
		}
	}
	return tx.Commit()
}
