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

	// The marks of KARMAX_MEMORY_FACTS=mark: memory_said is which notes there
	// are and when each was said, memory_marks what one says of another.
	`CREATE TABLE IF NOT EXISTS memory_said (
		id        TEXT PRIMARY KEY,
		namespace TEXT NOT NULL,
		doc       TEXT NOT NULL,
		path      TEXT NOT NULL,
		fact      TEXT NOT NULL,
		at        INT8 NOT NULL,
		ends      INT8 NOT NULL,
		waiting   INT8 NOT NULL
	)`,
	`CREATE INDEX IF NOT EXISTS idx_memory_said_doc ON memory_said(doc)`,
	`CREATE INDEX IF NOT EXISTS idx_memory_said_waiting ON memory_said(namespace, waiting)`,

	`CREATE TABLE IF NOT EXISTS memory_marks (
		id        TEXT PRIMARY KEY,
		namespace TEXT NOT NULL,
		kind      TEXT NOT NULL,
		old_doc   TEXT NOT NULL,
		old_path  TEXT NOT NULL,
		old_fact  TEXT NOT NULL,
		old_text  TEXT NOT NULL,
		old_at    INT8 NOT NULL,
		new_doc   TEXT NOT NULL,
		new_path  TEXT NOT NULL,
		new_fact  TEXT NOT NULL,
		new_text  TEXT NOT NULL,
		new_at    INT8 NOT NULL,
		p         REAL NOT NULL,
		sure      REAL NOT NULL,
		question  TEXT NOT NULL,
		entry     TEXT NOT NULL,
		at        INT8 NOT NULL,
		undone    INT8 NOT NULL
	)`,
	`CREATE INDEX IF NOT EXISTS idx_memory_marks_old ON memory_marks(old_doc)`,
	`CREATE INDEX IF NOT EXISTS idx_memory_marks_new ON memory_marks(new_doc)`,
	`CREATE INDEX IF NOT EXISTS idx_memory_marks_at ON memory_marks(namespace, at)`,
	`CREATE INDEX IF NOT EXISTS idx_memory_marks_kind ON memory_marks(namespace, kind, undone)`,
}

func init() { migrations = append(migrations, factsMigrations...) }
