package ledger

import (
	"database/sql"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/observe"
)

// skill_uses is every time a task's agent, or a project's lead, opened a skill, from its sessions' transcripts: it stays
// when those are gone. early is a use from the same conversation while it was on other work of whoever gave the task.
// skill_looks is when a transcript was last read for it: without a row nothing is known.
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
// failed is dropped. early says of a use that it is not from the work itself.
func (db *DB) KeepSkillUses(kind, ref string, uses []observe.SkillUse, failed []string, early func(observe.SkillUse) bool, now time.Time) error {
	tx, err := db.sql.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, u := range uses {
		if _, err := tx.Exec(`INSERT OR IGNORE INTO skill_uses(kind, ref, call, skill, at, early) VALUES(?,?,?,?,?,?)`,
			kind, ref, u.Call, u.Skill, u.At.Unix(), early(u)); err != nil {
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

// SkillCount is how often a skill was opened, and when first. Early says it was opened on other work in the same
// conversation; Times does not count that.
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

// AgentSpans is when the tasks now or last on an agent were open, and task's own wherever it was, with who gave each.
func (db *DB) AgentSpans(agent, task string) (out []TaskSpan, _ error) {
	rows, err := db.sql.Query(`SELECT t.id, COALESCE(t.assigner,''), w.began, w.ended FROM tasks t JOIN work_spans w ON w.kind='task' AND w.ref=t.id
		WHERE t.agent=? OR t.id=?`, agent, task)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var s TaskSpan
		var began int64
		var ended sql.NullInt64
		if err := rows.Scan(&s.Task, &s.Assigner, &began, &ended); err != nil {
			return nil, err
		}
		s.Began, s.Ended = time.Unix(began, 0), fromUnix(ended)
		out = append(out, s)
	}
	return out, rows.Err()
}

// TaskSpan is one time a task was open; Ended is zero while it is.
type TaskSpan struct {
	Task, Assigner string
	Began, Ended   time.Time
}

// Has says that the task was open at a time, to the second as the ledger keeps it.
func (s TaskSpan) Has(at time.Time) bool {
	return at.Unix() >= s.Began.Unix() && (s.Ended.IsZero() || at.Unix() <= s.Ended.Unix())
}
