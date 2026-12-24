package store

// What internal/workroute decided about each event: ids and numbers, never a
// message's text. A row is written before the decision is applied, so a retry
// applies the same one. bus_id is the event log's id, by which the words can
// be read back while the log keeps them. waiting is 1 while the model never
// answered about the event and should be asked again. at is Unix seconds, placed
// milliseconds. An event that names no piece of work has a row too, with why.
// Additive, and empty until KARMAX_WORK is set.
var workRouteMigrations = []string{
	`CREATE TABLE IF NOT EXISTS work_decisions (
		event_id TEXT PRIMARY KEY,
		bus_id   TEXT NOT NULL,
		boundary TEXT NOT NULL,
		chat     TEXT NOT NULL DEFAULT '',
		msg_id   TEXT NOT NULL DEFAULT '',
		at       INT8 NOT NULL,
		placed   INT8 NOT NULL,
		applied  INTEGER NOT NULL DEFAULT 0,
		waiting  INTEGER NOT NULL DEFAULT 0,
		how      TEXT NOT NULL DEFAULT '',
		reason   TEXT NOT NULL DEFAULT '',
		doc      TEXT NOT NULL
	)`,
	`CREATE INDEX IF NOT EXISTS idx_work_decisions_chat ON work_decisions(chat, at)`,
	`CREATE INDEX IF NOT EXISTS idx_work_decisions_msg ON work_decisions(chat, msg_id)`,
	`CREATE INDEX IF NOT EXISTS idx_work_decisions_waiting ON work_decisions(waiting, at)`,
	`CREATE INDEX IF NOT EXISTS idx_work_decisions_bus ON work_decisions(bus_id)`,
}

func init() { migrations = append(migrations, workRouteMigrations...) }
