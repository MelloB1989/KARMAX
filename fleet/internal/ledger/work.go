package ledger

import (
	"database/sql"
	"errors"
	"sort"
	"time"
)

// What a task has to do with KARMAX's record of live work: its work item,
// the memory pack its brief carried, and what was written to the item.
const workSchema = `
CREATE TABLE IF NOT EXISTS task_work (
  task TEXT PRIMARY KEY, item TEXT NOT NULL DEFAULT '', link TEXT NOT NULL DEFAULT '', own TEXT NOT NULL DEFAULT '',
  seen TEXT NOT NULL DEFAULT '', pack TEXT NOT NULL DEFAULT '', pack_why TEXT NOT NULL DEFAULT '',
  pack_hash TEXT NOT NULL DEFAULT '', pack_at INTEGER, epoch INTEGER NOT NULL DEFAULT 0);
CREATE TABLE IF NOT EXISTS task_work_left (task TEXT NOT NULL, item TEXT NOT NULL, PRIMARY KEY (task, item));
CREATE TABLE IF NOT EXISTS task_work_events (
  id INTEGER PRIMARY KEY AUTOINCREMENT, task TEXT NOT NULL, key TEXT NOT NULL, text TEXT NOT NULL, at INTEGER NOT NULL,
  tries INTEGER NOT NULL DEFAULT 0, sent INTEGER, error TEXT NOT NULL DEFAULT '', UNIQUE(task, key));
`

// Link is whether a task's work item may be written to.
const (
	LinkUnchecked = ""        // KARMAX has not said yet
	LinkOK        = "ok"      // same company as the task's repository, or no repository
	LinkRefused   = "refused" // no such item, or another company's
)

// Own is whether the task owns its item.
const (
	OwnUnknown  = ""
	OwnYes      = "yes"
	OwnOther    = "other"    // someone else had it, or took it over
	OwnReleased = "released" // the task closed and gave it up
)

// TaskWork is a task's row.
type TaskWork struct {
	Item string `json:"item,omitempty"`
	Link string `json:"link,omitempty"`
	Own  string `json:"own,omitempty"`
	// Pack is "yes", "no" (PackWhy says why) or "" when it was never due.
	Pack     string `json:"pack,omitempty"`
	PackWhy  string `json:"pack_why,omitempty"`
	PackHash string `json:"pack_hash,omitempty"`
	// Seen is what the agent was last told of the item, fleetd's own form.
	Seen string `json:"-"`
	// Epoch is the item's when the task got it: another one is another owner.
	Epoch int64 `json:"-"`
}

const workColumns = `COALESCE(w.item,''), COALESCE(w.link,''), COALESCE(w.own,''), COALESCE(w.pack,''),
	COALESCE(w.pack_why,''), COALESCE(w.pack_hash,''), COALESCE(w.seen,''), COALESCE(w.epoch,0)`

func (w *TaskWork) into() []any {
	return []any{&w.Item, &w.Link, &w.Own, &w.Pack, &w.PackWhy, &w.PackHash, &w.Seen, &w.Epoch}
}

// orNil leaves a task that has nothing here without a "work" in its JSON.
func (w TaskWork) orNil() *TaskWork {
	if w == (TaskWork{}) {
		return nil
	}
	return &w
}

// TaskWork is a task's row, zero when it has none.
func (db *DB) TaskWork(task string) (TaskWork, error) {
	var w TaskWork
	err := db.sql.QueryRow(`SELECT `+workColumns+` FROM task_work w WHERE task=?`, task).Scan(w.into()...)
	if errors.Is(err, sql.ErrNoRows) {
		err = nil
	}
	return w, err
}

// SetTaskItem starts a task's row afresh with its work item ("" for none). The
// one it was on before is kept in LeftItems, as the task may still own it.
func (db *DB) SetTaskItem(task, item string) error {
	tx, err := db.sql.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, q := range []struct {
		sql  string
		args []any
	}{
		{`INSERT INTO task_work_left(task, item) SELECT task, item FROM task_work WHERE task=? AND item<>'' AND item<>?
			AND link<>? AND own NOT IN (?,?) ON CONFLICT DO NOTHING`, []any{task, item, LinkRefused, OwnOther, OwnReleased}},
		{`DELETE FROM task_work_left WHERE task=? AND item=?`, []any{task, item}},
		{`INSERT INTO task_work(task, item) VALUES(?,?) ON CONFLICT(task) DO UPDATE SET item=excluded.item, link='', own='',
			seen='', epoch=0, pack='', pack_why='', pack_hash='', pack_at=NULL`, []any{task, item}},
	} {
		if _, err := tx.Exec(q.sql, q.args...); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// LeftItem is a work item a task was on before it was run again on another.
type LeftItem struct{ Task, Item string }

// LeftItems are those whose claim may still have to be given up.
func (db *DB) LeftItems() ([]LeftItem, error) {
	rows, err := db.sql.Query(`SELECT task, item FROM task_work_left ORDER BY task, item`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []LeftItem
	for rows.Next() {
		var l LeftItem
		if err := rows.Scan(&l.Task, &l.Item); err != nil {
			return nil, err
		}
		out = append(out, l)
	}
	return out, rows.Err()
}

// EndLeftItem forgets one: its claim is given up.
func (db *DB) EndLeftItem(l LeftItem) error {
	_, err := db.sql.Exec(`DELETE FROM task_work_left WHERE task=? AND item=?`, l.Task, l.Item)
	return err
}

// SetTaskPack records whether a task got its pack: its hash, or why not.
func (db *DB) SetTaskPack(task, hash, why string, at time.Time) error {
	pack := "yes"
	if hash == "" {
		pack = "no"
	}
	_, err := db.sql.Exec(`INSERT INTO task_work(task, pack, pack_why, pack_hash, pack_at) VALUES(?,?,?,?,?)
		ON CONFLICT(task) DO UPDATE SET pack=excluded.pack, pack_why=excluded.pack_why, pack_hash=excluded.pack_hash,
		pack_at=excluded.pack_at`, task, pack, why, hash, at.Unix())
	return err
}

// SetTaskLink records whether a task's item may be written to.
func (db *DB) SetTaskLink(task, link string) error {
	_, err := db.sql.Exec(`UPDATE task_work SET link=? WHERE task=?`, link, task)
	return err
}

// SetTaskOwn records whether a task owns its item, and the item's epoch.
func (db *DB) SetTaskOwn(task, own string, epoch int64) error {
	_, err := db.sql.Exec(`UPDATE task_work SET own=?, epoch=? WHERE task=?`, own, epoch, task)
	return err
}

// SetTaskSeen records what a task's agent was last told of its item.
func (db *DB) SetTaskSeen(task, seen string) error {
	_, err := db.sql.Exec(`UPDATE task_work SET seen=? WHERE task=?`, seen, task)
	return err
}

// WorkTasks are the tasks KARMAX may still have to be told about: on a work
// item or given a pack, and open or closed since `since`, oldest first. A
// closed one whose events are all settled is left out once it gave up its item.
func (db *DB) WorkTasks(since time.Time) ([]Task, error) {
	rows, err := db.sql.Query(`SELECT t.id FROM tasks t JOIN task_work w ON w.task=t.id
		WHERE (w.item<>'' AND w.link<>? OR w.pack='yes') AND (t.closed IS NULL OR t.closed>=? AND NOT (
			(w.item='' OR w.link=? OR w.own IN (?,?) AND EXISTS (SELECT 1 FROM task_work_events e WHERE e.task=t.id AND e.key='finish'))
			AND (w.pack<>'yes' OR EXISTS (SELECT 1 FROM task_work_events e WHERE e.task=t.id AND e.key='receipt-'||w.pack_hash))
			AND NOT EXISTS (SELECT 1 FROM task_work_events e WHERE e.task=t.id AND e.sent IS NULL)))
		ORDER BY t.assigned, t.id`, LinkRefused, since.Unix(), LinkRefused, OwnReleased, OwnOther)
	if err != nil {
		return nil, err
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return nil, err
		}
		ids = append(ids, id)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return nil, err
	}
	out := make([]Task, 0, len(ids))
	for _, id := range ids {
		t, err := db.Task(id)
		if err != nil {
			return nil, err
		}
		out = append(out, *t)
	}
	return out, nil
}

// Briefed says a task's agent was given something under it.
func (db *DB) Briefed(task string) (bool, error) {
	var n int
	err := db.sql.QueryRow(`SELECT count(*) FROM relays r JOIN tasks t ON t.id=r.task
		WHERE r.task=? AND r.recipient=t.agent AND r.delivered=1`, task).Scan(&n)
	return n > 0, err
}

// ToldBefore says a receiver was sent this very text already.
func (db *DB) ToldBefore(to, text string) (bool, error) {
	var n int
	err := db.sql.QueryRow(`SELECT count(*) FROM relays WHERE recipient=? AND text=?`, to, text).Scan(&n)
	return n > 0, err
}

// WorkEvent is one line for a task's work item, waiting to be sent or sent.
type WorkEvent struct {
	ID    int64
	Task  string
	Key   string
	Text  string
	Tries int
}

// AddWorkEvent queues an event, once for each key of a task.
func (db *DB) AddWorkEvent(task, key, text string, at time.Time) error {
	_, err := db.sql.Exec(`INSERT INTO task_work_events(task, key, text, at) VALUES(?,?,?,?) ON CONFLICT(task, key) DO NOTHING`,
		task, key, text, at.Unix())
	return err
}

// UnsentWorkEvents are a task's queued events, oldest first but its start before all.
func (db *DB) UnsentWorkEvents(task string) ([]WorkEvent, error) {
	rows, err := db.sql.Query(`SELECT id, task, key, text, tries FROM task_work_events WHERE task=? AND sent IS NULL ORDER BY key<>'start', id`, task)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []WorkEvent
	for rows.Next() {
		var e WorkEvent
		if err := rows.Scan(&e.ID, &e.Task, &e.Key, &e.Text, &e.Tries); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// TryWorkEvent counts a try before it is made, so that a fleetd that dies in
// the middle of one knows KARMAX may have it.
func (db *DB) TryWorkEvent(id int64) error {
	_, err := db.sql.Exec(`UPDATE task_work_events SET tries=tries+1 WHERE id=?`, id)
	return err
}

// EndWorkEvent marks an event as settled: KARMAX has it, or refused it.
func (db *DB) EndWorkEvent(id int64, refused string, at time.Time) error {
	_, err := db.sql.Exec(`UPDATE task_work_events SET sent=?, error=? WHERE id=?`, at.Unix(), refused, id)
	return err
}

// PackCount is how many of the operator's own tasks started with a memory
// pack. Others are the tasks that never may: a guest's, a sandbox's, a
// project lead's, fleetd's reviews.
type PackCount struct {
	Since  time.Time    `json:"since"`
	Tasks  int          `json:"tasks"`
	Packs  int          `json:"packs"`
	Items  int          `json:"with_item"`
	Others int          `json:"not_the_operators"`
	Why    []PackReason `json:"without,omitempty"`
}

// PackReason counts the tasks that got none for one reason.
type PackReason struct {
	Why   string `json:"why"`
	Tasks int    `json:"tasks"`
}

// PackCount counts the tasks assigned since a time.
func (db *DB) PackCount(since time.Time) (PackCount, error) {
	out := PackCount{Since: since}
	ts, err := db.Tasks(false, "", 0)
	if err != nil {
		return out, err
	}
	why := map[string]int{}
	for _, t := range ts {
		if t.Assigned.Before(since) {
			continue
		}
		if !t.AdminWork {
			out.Others++
			continue
		}
		out.Tasks++
		w := TaskWork{}
		if t.Work != nil {
			w = *t.Work
		}
		if w.Item != "" {
			out.Items++
		}
		switch {
		case w.Pack == "yes":
			out.Packs++
		case w.PackWhy != "":
			why[w.PackWhy]++
		default:
			why["packs were off, or the task had no brief"]++
		}
	}
	for k, n := range why {
		out.Why = append(out.Why, PackReason{Why: k, Tasks: n})
	}
	sort.Slice(out.Why, func(i, j int) bool {
		a, b := out.Why[i], out.Why[j]
		return a.Tasks > b.Tasks || a.Tasks == b.Tasks && a.Why < b.Why
	})
	return out, nil
}
