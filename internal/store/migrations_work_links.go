package store

// Links from what is written down back to the message it came from, so that a
// deleted message is taken out of its own rows and no others (scrub_store.go).
// Additive: rows from before have no link and are left alone. The name of
// this file puts it after every file whose tables it touches.
var linkMigrations = []string{
	`ALTER TABLE chat_history ADD COLUMN turn_id TEXT NOT NULL DEFAULT ''`,
	`CREATE INDEX IF NOT EXISTS idx_chat_turn ON chat_history(turn_id)`,
	`ALTER TABLE waiters ADD COLUMN event_id TEXT NOT NULL DEFAULT ''`,
	`CREATE INDEX IF NOT EXISTS idx_waiters_event ON waiters(event_id)`,
	`CREATE INDEX IF NOT EXISTS idx_loop_triggers_event ON loop_triggers(event_id)`,
	`CREATE INDEX IF NOT EXISTS idx_dead_letters_event ON event_dead_letters(event_id)`,
	`CREATE INDEX IF NOT EXISTS idx_work_notes_event ON work_notes(event_id)`,
	// Which part of a turn's text came from which event (Place, as JSON).
	`ALTER TABLE chat_history ADD COLUMN places TEXT NOT NULL DEFAULT ''`,
	// The messages a compaction summed up, by the summary made of them:
	// dropped lists the deleted messages' events the summary was undone for.
	`CREATE TABLE IF NOT EXISTS chat_summarized (
		id         TEXT PRIMARY KEY,
		agent_id   TEXT NOT NULL,
		summary_id TEXT NOT NULL,
		turn_id    TEXT NOT NULL DEFAULT '',
		pos        INT8 NOT NULL,
		role       TEXT NOT NULL,
		content    TEXT NOT NULL,
		places     TEXT NOT NULL DEFAULT '',
		dropped    TEXT NOT NULL DEFAULT '',
		at         INT8 NOT NULL
	)`,
	`CREATE INDEX IF NOT EXISTS idx_chat_summarized_turn ON chat_summarized(turn_id)`,
	`CREATE INDEX IF NOT EXISTS idx_chat_summarized_summary ON chat_summarized(summary_id)`,
	// The events a short-term value was written for: more than one, for a
	// value a loop keeps adding to.
	`CREATE TABLE IF NOT EXISTS kv_sources (
		event_id TEXT NOT NULL,
		grp      TEXT NOT NULL,
		key      TEXT NOT NULL,
		PRIMARY KEY (event_id, grp, key)
	)`,
}

func init() { migrations = append(migrations, linkMigrations...) }
