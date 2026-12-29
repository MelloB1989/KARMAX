package ledger

import (
	"database/sql"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/observe"
)

// skill_uses is every time a task's agent, or a project's lead, opened a skill, from its sessions' transcripts: it stays
// when those are gone. early is a use from before the task, in the conversation it went on in. skill_looks is when a
// transcript was last read for it: without a row nothing is known.
const skillUsesSchema = `
CREATE TABLE IF NOT EXISTS skill_uses (kind TEXT NOT NULL, ref TEXT NOT NULL, call TEXT NOT NULL, skill TEXT NOT NULL,
  at INTEGER NOT NULL, early INTEGER NOT NULL, PRIMARY KEY (kind, ref, call, skill));
CREATE TABLE IF NOT EXISTS skill_looks (kind TEXT NOT NULL, ref TEXT NOT NULL, at INTEGER NOT NULL, PRIMARY KEY (kind, ref));
`

// Whose skill uses are kept: a task's (its id) or a project's lead's (the project's id).
const (
	SkillsOfTask = "task"
	SkillsOfLead = "lead"
)

// KeepSkillUses files what was read of a transcript at now. A use filed before is not filed twice; one whose call
// failed is dropped.
func (db *DB) KeepSkillUses(kind, ref string, uses []observe.SkillUse, failed []string, began, now time.Time) error {
	tx, err := db.sql.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, u := range uses {
		if _, err := tx.Exec(`INSERT OR IGNORE INTO skill_uses(kind, ref, call, skill, at, early) VALUES(?,?,?,?,?,?)`,
			kind, ref, u.Call, u.Skill, u.At.Unix(), u.At.Unix() < began.Unix()); err != nil {
			return err
		}
	}
	for _, c := range failed {
		if _, err := tx.Exec(`DELETE FROM skill_uses WHERE kind=? AND ref=? AND call=?`, kind, ref, c); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(`INSERT INTO skill_looks(kind, ref, at) VALUES(?,?,?) ON CONFLICT(kind, ref) DO UPDATE SET at=excluded.at`,
		kind, ref, now.Unix()); err != nil {
		return err
	}
	return tx.Commit()
}

// SkillCount is how often a skill was opened, and when first. Early says it was open before the task began; Times does
// not count that.
type SkillCount struct {
	Skill string
	First time.Time
	Times int
	Early bool
}

// SkillUses is which skills were opened, the first opened first, and when that was last read: zero when never.
func (db *DB) SkillUses(kind, ref string) (out []SkillCount, read time.Time, _ error) {
	var at sql.NullInt64
	if err := db.sql.QueryRow(`SELECT max(at) FROM skill_looks WHERE kind=? AND ref=?`, kind, ref).Scan(&at); err != nil || !at.Valid {
		return nil, time.Time{}, err
	}
	rows, err := db.sql.Query(`SELECT skill, min(at), sum(1-early), max(early) FROM skill_uses WHERE kind=? AND ref=?
		GROUP BY skill ORDER BY min(at), skill`, kind, ref)
	if err != nil {
		return nil, time.Time{}, err
	}
	defer rows.Close()
	for rows.Next() {
		var c SkillCount
		var first int64
		if err := rows.Scan(&c.Skill, &first, &c.Times, &c.Early); err != nil {
			return nil, time.Time{}, err
		}
		c.First = time.Unix(first, 0)
		out = append(out, c)
	}
	return out, time.Unix(at.Int64, 0), rows.Err()
}

// TaskSpan is from when a task was first open until when it was last; ended is zero while it is open.
func (db *DB) TaskSpan(task string) (began, ended time.Time, _ error) {
	var from, to sql.NullInt64
	var open int
	err := db.sql.QueryRow(`SELECT min(began), max(ended), count(*)-count(ended) FROM work_spans WHERE kind='task' AND ref=?`, task).Scan(&from, &to, &open)
	if from.Valid {
		began = time.Unix(from.Int64, 0)
	}
	if to.Valid && open == 0 {
		ended = time.Unix(to.Int64, 0)
	}
	return began, ended, err
}
