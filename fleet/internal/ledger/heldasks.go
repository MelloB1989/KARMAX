package ledger

import "time"

// approval_asks are project approvals that go to the operator's chats later, unless somebody decides before.
const heldAsksSchema = `
CREATE TABLE IF NOT EXISTS approval_asks (approval INTEGER PRIMARY KEY, title TEXT NOT NULL, body TEXT NOT NULL, due INTEGER NOT NULL);
`

// HeldAsk is such an approval, with the words it is asked in.
type HeldAsk struct {
	Approval    int64
	Title, Body string
	Due         time.Time
}

// HoldAsk keeps an ask until it is due, or puts it off.
func (db *DB) HoldAsk(h HeldAsk) error {
	_, err := db.sql.Exec(`INSERT OR REPLACE INTO approval_asks(approval, title, body, due) VALUES(?,?,?,?)`, h.Approval, h.Title, h.Body, h.Due.Unix())
	return err
}

// DueAsks are those to go out by now, the longest due first.
func (db *DB) DueAsks(now time.Time) (out []HeldAsk, err error) {
	rows, err := db.sql.Query(`SELECT approval, title, body, due FROM approval_asks WHERE due<=? ORDER BY due, approval`, now.Unix())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var h HeldAsk
		var due int64
		if err := rows.Scan(&h.Approval, &h.Title, &h.Body, &due); err != nil {
			return nil, err
		}
		h.Due = time.Unix(due, 0)
		out = append(out, h)
	}
	return out, rows.Err()
}

// DropAsk forgets one: it is out, or nobody waits for it any more.
func (db *DB) DropAsk(approval int64) error {
	_, err := db.sql.Exec(`DELETE FROM approval_asks WHERE approval=?`, approval)
	return err
}
