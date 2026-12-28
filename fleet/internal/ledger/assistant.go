package ledger

import "time"

// KARMAX keeps its own approvals and names them by words; people's lists have numbers. fleetd gives each one a number
// of its own, above every approval of the fleet and below 2^53, which is as far as a JSON number is whole everywhere.

const assistantSchema = `
CREATE TABLE IF NOT EXISTS assistant_approvals (
  n INTEGER PRIMARY KEY AUTOINCREMENT, proposal TEXT NOT NULL UNIQUE, at INTEGER NOT NULL);
`

const assistantFrom = int64(1) << 40

// OfAssistant says that a number is one of KARMAX's own approvals.
func OfAssistant(id int64) bool { return id >= assistantFrom }

// AssistantNumber is the number of an approval of KARMAX, the same each time.
func (db *DB) AssistantNumber(proposal string, now time.Time) (int64, error) {
	if _, err := db.sql.Exec(`INSERT INTO assistant_approvals(proposal, at) SELECT ?, ? WHERE NOT EXISTS (SELECT 1 FROM assistant_approvals WHERE proposal=?)`,
		proposal, now.Unix(), proposal); err != nil {
		return 0, err
	}
	var n int64
	err := db.sql.QueryRow(`SELECT n FROM assistant_approvals WHERE proposal=?`, proposal).Scan(&n)
	return assistantFrom + n, err
}

// ApprovalsMoved wakes who waits for a change of any approval.
func (db *DB) ApprovalsMoved() { db.approvals.fire() }
