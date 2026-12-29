package ledger

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/observe"
)

// skill_uses is every time a task's agent, or a project's lead, opened a skill, from its sessions' transcripts: it stays
// when those are gone. skill_looks is when a transcript was last read for it, without a row nothing is known; restored says
// that one of its sessions had worked before it, so that a skill may have been opened there. restored_sessions is when an
// archived session was last put on an agent.
const skillUsesSchema = `
CREATE TABLE IF NOT EXISTS skill_uses (kind TEXT NOT NULL, ref TEXT NOT NULL, call TEXT NOT NULL, skill TEXT NOT NULL,
  at INTEGER NOT NULL, PRIMARY KEY (kind, ref, call, skill));
CREATE TABLE IF NOT EXISTS skill_looks (kind TEXT NOT NULL, ref TEXT NOT NULL, at INTEGER NOT NULL, restored INTEGER NOT NULL,
  PRIMARY KEY (kind, ref));
CREATE TABLE IF NOT EXISTS restored_sessions (session TEXT PRIMARY KEY, at INTEGER NOT NULL);
`

// Whose skill uses are kept: a task's (its id) or a project's lead's (the project's id).
const (
	SkillsOfTask = "task"
	SkillsOfLead = "lead"
)

// mostUses is how many uses one reading files: no work has so many, and others wait for the ledger meanwhile.
const mostUses = 1000

// KeepSkillUses files what was read of a transcript at now. A use filed before is not filed twice; one whose call
// failed is dropped.
func (db *DB) KeepSkillUses(ctx context.Context, kind, ref string, uses []observe.SkillUse, failed []string, restored bool, now time.Time) error {
	tx, err := db.sql.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, u := range uses[:min(len(uses), mostUses)] {
		if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO skill_uses(kind, ref, call, skill, at) VALUES(?,?,?,?,?)`,
			kind, ref, u.Call, u.Skill, u.At.Unix()); err != nil {
			return err
		}
	}
	calls, err := tx.QueryContext(ctx, `SELECT DISTINCT call FROM skill_uses WHERE kind=? AND ref=?`, kind, ref)
	if err != nil {
		return err
	}
	defer calls.Close()
	filed := map[string]bool{}
	for calls.Next() {
		var c string
		if err := calls.Scan(&c); err != nil {
			return err
		}
		filed[c] = true
	}
	if err := calls.Err(); err != nil {
		return err
	}
	for _, c := range failed { // any tool's: few are of a skill
		if !filed[c] {
			continue
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM skill_uses WHERE kind=? AND ref=? AND call=?`, kind, ref, c); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO skill_looks(kind, ref, at, restored) VALUES(?,?,?,?)
		ON CONFLICT(kind, ref) DO UPDATE SET at=excluded.at, restored=max(restored, excluded.restored)`, kind, ref, now.Unix(), restored); err != nil {
		return err
	}
	return tx.Commit()
}

// SkillCount is how often a skill was opened, and when first.
type SkillCount struct {
	Skill string
	First time.Time
	Times int
}

// SkillUses is which skills were opened, the first opened first, and when that was last read: zero when never.
// restored says that a session of it had worked before.
func (db *DB) SkillUses(kind, ref string) (out []SkillCount, read time.Time, restored bool, _ error) {
	var at int64
	err := db.sql.QueryRow(`SELECT at, restored FROM skill_looks WHERE kind=? AND ref=?`, kind, ref).Scan(&at, &restored)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, time.Time{}, false, nil
	}
	if err != nil {
		return nil, time.Time{}, false, err
	}
	rows, err := db.sql.Query(`SELECT skill, min(at), count(*) FROM skill_uses WHERE kind=? AND ref=?
		GROUP BY skill ORDER BY min(at), skill`, kind, ref)
	if err != nil {
		return nil, time.Time{}, false, err
	}
	defer rows.Close()
	for rows.Next() {
		var c SkillCount
		var first int64
		if err := rows.Scan(&c.Skill, &first, &c.Times); err != nil {
			return nil, time.Time{}, false, err
		}
		c.First = time.Unix(first, 0)
		out = append(out, c)
	}
	return out, time.Unix(at, 0), restored, rows.Err()
}

// SessionRestored records that an archived session goes on, on whichever agent, from at.
func (db *DB) SessionRestored(session string, at time.Time) error {
	_, err := db.sql.Exec(`INSERT OR REPLACE INTO restored_sessions(session, at) VALUES(?,?)`, session, at.Unix())
	return err
}

// RestoredAt is when a session was last restored: zero when never.
func (db *DB) RestoredAt(ctx context.Context, session string) (time.Time, error) {
	var at sql.NullInt64
	err := db.sql.QueryRowContext(ctx, `SELECT max(at) FROM restored_sessions WHERE session=?`, session).Scan(&at)
	return fromUnix(at), err
}

// AgentSpans is when each task was open on an agent, of those open there after since; Ended is zero while it is.
func (db *DB) AgentSpans(ctx context.Context, agent string, since time.Time) (map[string][]Span, error) {
	rows, err := db.sql.QueryContext(ctx, `SELECT kind, ref, began, ended FROM work_spans WHERE kind='task' AND agent=? AND (ended IS NULL OR ended>?)`,
		agent, since.Unix())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string][]Span{}
	for rows.Next() {
		var s Span
		var began int64
		var ended sql.NullInt64
		if err := rows.Scan(&s.Kind, &s.Ref, &began, &ended); err != nil {
			return nil, err
		}
		s.Began, s.Ended = time.Unix(began, 0), fromUnix(ended)
		out[s.Ref] = append(out[s.Ref], s)
	}
	return out, rows.Err()
}
