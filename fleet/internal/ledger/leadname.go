package ledger

// RenameSession files what was a session's under another name of it: the tasks it gave, its messages and inbox,
// its events and approvals, and how far it has read. A second time it changes nothing.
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
		`UPDATE OR IGNORE askers SET name=? WHERE name=?`,
		`UPDATE OR IGNORE cursors SET reader=? WHERE reader=?`,
	} {
		if _, err := tx.Exec(q, to, from); err != nil {
			return err
		}
	}
	return tx.Commit()
}
