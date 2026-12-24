package store

// The tables of the memory rules (KARMAX_MEMORY_FACTS). All additive, and empty
// until the switch is set.
//
// memory_tellings is what was said: one row for each claim of a message.
// Everything else is worked out from it. memory_values is which document holds
// which value now, memory_names the names a question or a subject goes by, and
// memory_rooms who was in a chat, and between which two looks at it.
//
// Times are Unix milliseconds.
var factsMigrations = []string{
	`CREATE TABLE IF NOT EXISTS memory_tellings (
		id        TEXT PRIMARY KEY,
		namespace TEXT NOT NULL,
		question  TEXT NOT NULL,
		message   TEXT NOT NULL,
		said_at   INT8 NOT NULL,
		telling   TEXT NOT NULL
	)`,
	`CREATE INDEX IF NOT EXISTS idx_memory_tellings_ns ON memory_tellings(namespace)`,

	`CREATE TABLE IF NOT EXISTS memory_values (
		id        TEXT PRIMARY KEY,
		namespace TEXT NOT NULL,
		path      TEXT NOT NULL,
		question  TEXT NOT NULL,
		entry     TEXT NOT NULL,
		at        INT8 NOT NULL
	)`,
	`CREATE INDEX IF NOT EXISTS idx_memory_values_ns ON memory_values(namespace)`,

	`CREATE TABLE IF NOT EXISTS memory_names (
		id        TEXT PRIMARY KEY,
		namespace TEXT NOT NULL,
		kind      TEXT NOT NULL,
		name      TEXT NOT NULL,
		means     TEXT NOT NULL,
		boundary  TEXT NOT NULL DEFAULT '',
		at        INT8 NOT NULL
	)`,
	`CREATE INDEX IF NOT EXISTS idx_memory_names_ns ON memory_names(namespace, kind)`,

	`CREATE TABLE IF NOT EXISTS memory_rooms (
		id         TEXT PRIMARY KEY,
		room       TEXT NOT NULL,
		members    TEXT NOT NULL,
		first_seen INT8 NOT NULL,
		last_seen  INT8 NOT NULL
	)`,
	`CREATE INDEX IF NOT EXISTS idx_memory_rooms_room ON memory_rooms(room, first_seen)`,

	// Who started the turn that made a task.
	`ALTER TABLE tasks ADD COLUMN memory_source TEXT NOT NULL DEFAULT ''`,
}

func init() { migrations = append(migrations, factsMigrations...) }
