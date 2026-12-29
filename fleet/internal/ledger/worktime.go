package ledger

import (
	"database/sql"
	"time"
)

// work_spans is when tasks were open, plan tasks ready to start, jobs queued and running and projects closed: the rows of those keep only
// their latest times. Triggers write it, so that no writer is forgotten and an older fleetd on this ledger keeps it too.
const workTimeSchema = `
CREATE TABLE IF NOT EXISTS work_spans (kind TEXT NOT NULL, ref TEXT NOT NULL, began INTEGER NOT NULL, ended INTEGER);
CREATE INDEX IF NOT EXISTS work_spans_ref ON work_spans(ref, kind);
CREATE TABLE IF NOT EXISTS lead_turns (project TEXT NOT NULL, at INTEGER NOT NULL, event TEXT NOT NULL, PRIMARY KEY (project, at, event));
CREATE TABLE IF NOT EXISTS time_recorded (one INTEGER PRIMARY KEY CHECK(one=1), since INTEGER NOT NULL);

CREATE TRIGGER IF NOT EXISTS span_task_new AFTER INSERT ON tasks WHEN NEW.assigned IS NOT NULL AND NEW.closed IS NULL BEGIN
  INSERT INTO work_spans(kind, ref, began) VALUES('task', NEW.id, NEW.assigned);
END;
CREATE TRIGGER IF NOT EXISTS span_task_closed AFTER UPDATE OF closed ON tasks WHEN NEW.closed IS NOT NULL BEGIN
  UPDATE work_spans SET ended=max(began, NEW.closed) WHERE ref=NEW.id AND kind='task' AND ended IS NULL;
END;
CREATE TRIGGER IF NOT EXISTS span_task_again AFTER UPDATE OF assigned, closed ON tasks
  WHEN NEW.closed IS NULL AND NEW.assigned IS NOT NULL AND (OLD.closed IS NOT NULL OR NEW.assigned IS NOT OLD.assigned) BEGIN
  UPDATE work_spans SET ended=max(began, NEW.assigned) WHERE ref=NEW.id AND kind='task' AND ended IS NULL;
  INSERT INTO work_spans(kind, ref, began) VALUES('task', NEW.id, CASE WHEN NEW.assigned IS NOT OLD.assigned THEN NEW.assigned
    ELSE CAST(strftime('%s','now') AS INTEGER) END); -- opened again: its row does not say when
END;

CREATE TRIGGER IF NOT EXISTS span_plan_new AFTER INSERT ON plan_tasks WHEN NEW.state='ready' BEGIN
  INSERT INTO work_spans(kind, ref, began) VALUES('ready', NEW.project||'/'||NEW.id, NEW.updated);
END;
CREATE TRIGGER IF NOT EXISTS span_plan_state AFTER UPDATE OF state ON plan_tasks WHEN NEW.state IS NOT OLD.state BEGIN
  UPDATE work_spans SET ended=max(began, NEW.updated) WHERE ref=NEW.project||'/'||NEW.id AND kind='ready' AND ended IS NULL;
  INSERT INTO work_spans(kind, ref, began) SELECT 'ready', NEW.project||'/'||NEW.id, NEW.updated WHERE NEW.state='ready';
END;

CREATE TRIGGER IF NOT EXISTS span_job_new AFTER INSERT ON jobs WHEN NEW.state='queued' BEGIN
  INSERT INTO work_spans(kind, ref, began) VALUES('queued', NEW.id, NEW.queued);
END;
CREATE TRIGGER IF NOT EXISTS span_job_state AFTER UPDATE OF state ON jobs WHEN NEW.state IS NOT OLD.state BEGIN
  UPDATE work_spans SET ended=max(began, CASE WHEN NEW.state='queued' THEN NEW.queued
      WHEN NEW.state IN ('starting','running') THEN COALESCE(NEW.started, CAST(strftime('%s','now') AS INTEGER))
      ELSE COALESCE(NEW.ended, CAST(strftime('%s','now') AS INTEGER)) END)
    WHERE ref=NEW.id AND ended IS NULL AND (kind='queued' OR kind='running' AND NEW.state NOT IN ('starting','running'));
  INSERT INTO work_spans(kind, ref, began) SELECT 'queued', NEW.id, NEW.queued WHERE NEW.state='queued';
  INSERT INTO work_spans(kind, ref, began) SELECT 'running', NEW.id, COALESCE(NEW.started, CAST(strftime('%s','now') AS INTEGER))
    WHERE NEW.state IN ('starting','running') AND OLD.state NOT IN ('starting','running');
END;

CREATE TRIGGER IF NOT EXISTS span_project_closed AFTER UPDATE OF state ON projects WHEN NEW.state='closed' AND OLD.state IS NOT 'closed' BEGIN
  INSERT INTO work_spans(kind, ref, began) VALUES('closed', NEW.id, COALESCE(NEW.closed_at, NEW.updated));
END;
CREATE TRIGGER IF NOT EXISTS span_project_again AFTER UPDATE OF state ON projects WHEN NEW.state<>'closed' AND OLD.state='closed' BEGIN
  UPDATE work_spans SET ended=max(began, NEW.updated) WHERE ref=NEW.id AND kind='closed' AND ended IS NULL;
END;
`

// Kinds of a Span.
// spanAgents keeps with a task's span whose it was. One from before it was kept has none, but for those still open.
const spanAgents = `
CREATE TRIGGER IF NOT EXISTS span_task_agent AFTER INSERT ON work_spans WHEN NEW.kind='task' BEGIN
  UPDATE work_spans SET agent=(SELECT agent FROM tasks WHERE id=NEW.ref) WHERE rowid=NEW.rowid;
END;
UPDATE work_spans SET agent=(SELECT agent FROM tasks WHERE id=ref) WHERE kind='task' AND ended IS NULL AND agent IS NULL;
`

const (
	SpanTask    = "task"    // a task was open
	SpanReady   = "ready"   // a plan task waited for an agent
	SpanQueued  = "queued"  // a job waited for a build host
	SpanRunning = "running" // a job ran
	SpanClosed  = "closed"  // a project was closed
)

// Span is one stretch of time; Ended is zero while it goes on. Ref is the task's, plan task's or job's id.
type Span struct {
	Kind, Ref    string
	Began, Ended time.Time
}

// startRecording fills work_spans, once in a ledger's life, with what the rows of an older fleetd still say, and
// records since when nothing is lost.
func startRecording(db *sql.DB, now time.Time) error {
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	res, err := tx.Exec(`INSERT OR IGNORE INTO time_recorded(one, since) VALUES(1, ?)`, now.Unix())
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil || n == 0 {
		return err
	}
	for _, q := range []string{
		`INSERT INTO work_spans(kind, ref, began, ended) SELECT 'task', id, assigned, max(assigned, closed) FROM tasks WHERE assigned IS NOT NULL`,
		`INSERT INTO work_spans(kind, ref, began, ended) SELECT 'ready', project||'/'||id, updated, NULL FROM plan_tasks WHERE state='ready'`,
		`INSERT INTO work_spans(kind, ref, began, ended) SELECT 'queued', id, queued, max(queued, COALESCE(started, ended)) FROM jobs`,
		`INSERT INTO work_spans(kind, ref, began, ended) SELECT 'running', id, started, max(started, ended) FROM jobs WHERE started IS NOT NULL`,
		`INSERT INTO work_spans(kind, ref, began, ended) SELECT 'closed', id, closed_at, NULL FROM projects WHERE state='closed' AND closed_at IS NOT NULL`,
	} {
		if _, err := tx.Exec(q); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// RecordedSince is since when work_spans misses nothing.
func (db *DB) RecordedSince() (time.Time, error) {
	var at int64
	err := db.sql.QueryRow(`SELECT since FROM time_recorded`).Scan(&at)
	return time.Unix(at, 0), err
}

// ProjectSpans is the spans of a project's tasks, plan tasks and jobs, oldest first.
func (db *DB) ProjectSpans(project string) ([]Span, error) {
	rows, err := db.sql.Query(`SELECT kind, ref, began, ended FROM work_spans WHERE
		kind='task' AND ref IN (SELECT id FROM tasks WHERE project=?1)
		OR kind='ready' AND ref IN (SELECT project||'/'||id FROM plan_tasks WHERE project=?1)
		OR kind IN ('queued','running') AND ref IN (SELECT id FROM jobs WHERE project=?1 OR task IN (SELECT id FROM tasks WHERE project=?1))
		OR kind='closed' AND ref=?1
		ORDER BY began, rowid`, project)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Span
	for rows.Next() {
		var s Span
		var began int64
		var ended sql.NullInt64
		if err := rows.Scan(&s.Kind, &s.Ref, &began, &ended); err != nil {
			return nil, err
		}
		s.Began, s.Ended = time.Unix(began, 0), fromUnix(ended)
		out = append(out, s)
	}
	return out, rows.Err()
}

// ProjectTask is a task filed under a project, with the plan task it is a run of.
type ProjectTask struct {
	ID, Item, Agent, Assigner string
	Outcome                   string    // of a closed one
	Assigned, Closed          time.Time // Closed is zero while it is open
}

// ProjectTasks is every task filed under a project, oldest first.
func (db *DB) ProjectTasks(project string) ([]ProjectTask, error) {
	rows, err := db.sql.Query(`SELECT id, COALESCE(item,''), COALESCE(agent,''), COALESCE(assigner,''),
		COALESCE(outcome,''), COALESCE(assigned,0), COALESCE(closed,0) FROM tasks WHERE project=? ORDER BY assigned, rowid`, project)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ProjectTask
	for rows.Next() {
		var t ProjectTask
		var assigned, closed int64
		if err := rows.Scan(&t.ID, &t.Item, &t.Agent, &t.Assigner, &t.Outcome, &assigned, &closed); err != nil {
			return nil, err
		}
		t.Assigned = time.Unix(assigned, 0)
		if closed != 0 {
			t.Closed = time.Unix(closed, 0)
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// PersonWait is a request or an approval of a project: Kind is "request" or "approval", What its kind or tool.
type PersonWait struct {
	Kind, What   string
	ID           int64
	Began, Ended time.Time
}

// PersonWaits is what a project asked people, oldest first.
func (db *DB) PersonWaits(project string, now time.Time) ([]PersonWait, error) {
	rows, err := db.sql.Query(`SELECT 'request', kind, id, created AS began, CASE WHEN state='open' THEN NULL ELSE closed END FROM requests WHERE project=?1
		UNION ALL SELECT 'approval', tool, id, at, COALESCE(decided, CASE WHEN state<>'pending' OR expires<=?2 THEN expires END) FROM approvals
			WHERE project=?1 OR task IN (SELECT id FROM tasks WHERE project=?1)
		ORDER BY began`, project, now.Unix())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []PersonWait
	for rows.Next() {
		var w PersonWait
		var began int64
		var ended sql.NullInt64
		if err := rows.Scan(&w.Kind, &w.What, &w.ID, &began, &ended); err != nil {
			return nil, err
		}
		w.Began, w.Ended = time.Unix(began, 0), fromUnix(ended)
		out = append(out, w)
	}
	return out, rows.Err()
}

// LeadTurn is the begin ("prompt", or "tool" for a turn begun without one) or the end ("stop") of a lead's turn.
type LeadTurn struct {
	At    time.Time
	Event string
}

// AddLeadTurns files a lead's turns; those on file stay.
func (db *DB) AddLeadTurns(project string, ts []LeadTurn) error {
	tx, err := db.sql.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, t := range ts {
		if _, err := tx.Exec(`INSERT OR IGNORE INTO lead_turns(project, at, event) VALUES(?,?,?)`, project, t.At.Unix(), t.Event); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// LeadTurns is a lead's turns, oldest first; of one second, an end comes before a begin.
func (db *DB) LeadTurns(project string) ([]LeadTurn, error) {
	rows, err := db.sql.Query(`SELECT at, event FROM lead_turns WHERE project=? ORDER BY at, event<>'stop'`, project)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []LeadTurn
	for rows.Next() {
		var at int64
		var t LeadTurn
		if err := rows.Scan(&at, &t.Event); err != nil {
			return nil, err
		}
		t.At = time.Unix(at, 0)
		out = append(out, t)
	}
	return out, rows.Err()
}
