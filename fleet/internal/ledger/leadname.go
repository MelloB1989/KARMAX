package ledger

// RenameSession files what was a session's under another name of it: the tasks it gave, its messages and inbox,
// its events and approvals, and how far it has read, the furthest of the two. A second time it changes nothing.
func (db *DB) RenameSession(from, to string) error {
	if from == "" || to == "" || from == to {
		return nil
	}
	tx, err := db.sql.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, q := range []string{
		`UPDATE tasks SET assigner=? WHERE assigner=?`,
		`UPDATE relays SET sender=? WHERE sender=?`,
		`UPDATE relays SET recipient=? WHERE recipient=?`,
		`UPDATE events SET agent=? WHERE agent=?`,
		`UPDATE approvals SET agent=? WHERE agent=?`,
		`INSERT INTO askers(name, at) SELECT ?, at FROM askers WHERE name=? ON CONFLICT(name) DO UPDATE SET at=max(at, excluded.at)`,
		`INSERT INTO cursors(reader, task, seen) SELECT ?, task, seen FROM cursors WHERE reader=?
			ON CONFLICT(task, reader) DO UPDATE SET seen=max(seen, excluded.seen)`,
	} {
		if _, err := tx.Exec(q, to, from); err != nil {
			return err
		}
	}
	for _, q := range []string{`DELETE FROM askers WHERE name=?`, `DELETE FROM cursors WHERE reader=?`} {
		if _, err := tx.Exec(q, from); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// HasName says that the ledger has something under a name, which RenameSession would move.
func (db *DB) HasName(name string) (bool, error) {
	var has bool
	err := db.sql.QueryRow(`SELECT EXISTS (SELECT 1 FROM tasks WHERE assigner=?1) OR EXISTS (SELECT 1 FROM relays WHERE sender=?1 OR recipient=?1)
		OR EXISTS (SELECT 1 FROM events WHERE agent=?1) OR EXISTS (SELECT 1 FROM approvals WHERE agent=?1)
		OR EXISTS (SELECT 1 FROM askers WHERE name=?1) OR EXISTS (SELECT 1 FROM cursors WHERE reader=?1)`, name).Scan(&has)
	return has, err
}
