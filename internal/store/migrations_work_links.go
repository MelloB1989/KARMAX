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
}

func init() { migrations = append(migrations, linkMigrations...) }
