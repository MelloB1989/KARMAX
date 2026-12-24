package store

// The tables of the agent's lanes (internal/agent/lanes.go): the events
// waiting for a turn, the turns that took them, and what each turn sent. All
// additive, and empty until KARMAX_COALESCE is set.
//
// Times are Unix milliseconds. INT8 is 64 bits on all three databases.
var laneMigrations = []string{
	// One row per event accepted, open until the turn that took it is over.
	// event_json is emptied then: the row stays only to recognise a repeat.
	`CREATE TABLE IF NOT EXISTS lane_events (
		event_id   TEXT PRIMARY KEY,
		agent_id   TEXT NOT NULL,
		lane       TEXT NOT NULL,
		item       TEXT NOT NULL DEFAULT '',
		pos        INT8 NOT NULL,
		event_json TEXT NOT NULL,
		screened   INTEGER NOT NULL DEFAULT 0,
		status     TEXT NOT NULL,
		batch_id   TEXT NOT NULL DEFAULT '',
		attempts   INTEGER NOT NULL DEFAULT 0,
		error      TEXT NOT NULL DEFAULT '',
		created_at INT8 NOT NULL,
		updated_at INT8 NOT NULL
	)`,
	`CREATE INDEX IF NOT EXISTS idx_lane_events_open ON lane_events(agent_id, status, pos)`,
	`CREATE INDEX IF NOT EXISTS idx_lane_events_batch ON lane_events(batch_id)`,

	// One row per turn. event_ids and lanes are JSON arrays, in order.
	`CREATE TABLE IF NOT EXISTS turn_batches (
		id          TEXT PRIMARY KEY,
		agent_id    TEXT NOT NULL,
		lanes       TEXT NOT NULL,
		event_ids   TEXT NOT NULL,
		status      TEXT NOT NULL,
		attempt     INTEGER NOT NULL DEFAULT 1,
		error       TEXT NOT NULL DEFAULT '',
		started_at  INT8 NOT NULL,
		finished_at INT8 NOT NULL DEFAULT 0
	)`,
	`CREATE INDEX IF NOT EXISTS idx_turn_batches_open ON turn_batches(agent_id, status)`,

	// One row per send, written before it goes and closed after: a row still
	// 'sending' after a crash may or may not have gone.
	`CREATE TABLE IF NOT EXISTS turn_sends (
		id         TEXT PRIMARY KEY,
		batch_id   TEXT NOT NULL,
		channel_id TEXT NOT NULL DEFAULT '',
		chat       TEXT NOT NULL DEFAULT '',
		thread     TEXT NOT NULL DEFAULT '',
		content    TEXT NOT NULL DEFAULT '',
		final      INTEGER NOT NULL DEFAULT 0,
		status     TEXT NOT NULL,
		created_at INT8 NOT NULL,
		updated_at INT8 NOT NULL
	)`,
	`CREATE INDEX IF NOT EXISTS idx_turn_sends_batch ON turn_sends(batch_id)`,
	// What a turn began that a read does not, before it runs (MarkBatchActed).
	`ALTER TABLE turn_batches ADD COLUMN acted TEXT NOT NULL DEFAULT ''`,
}

func init() { migrations = append(migrations, laneMigrations...) }
