package store

// The local index memory reading uses to find single notes, numbers and work
// items (KARMAX_MEMORY_FIND). It is a copy of what the memory store holds,
// filled in the background and rebuilt from the store whenever it is dropped:
// nothing in it is kept anywhere else, and nothing is lost with it.
//
// memory_find_docs is one row per document indexed, with when the store last
// said it changed; memory_find_notes one row per note (a section) of it.
var findMigrations = []string{
	`CREATE TABLE IF NOT EXISTS memory_find_docs (
		namespace TEXT NOT NULL,
		doc TEXT NOT NULL,
		updated INTEGER NOT NULL DEFAULT 0,
		indexed_at INTEGER NOT NULL DEFAULT 0,
		PRIMARY KEY (namespace, doc)
	)`,
	`CREATE TABLE IF NOT EXISTS memory_find_notes (
		namespace TEXT NOT NULL,
		doc TEXT NOT NULL,
		fact TEXT NOT NULL,
		seq INTEGER NOT NULL DEFAULT 0,
		header TEXT NOT NULL DEFAULT '',
		body TEXT NOT NULL,
		PRIMARY KEY (namespace, doc, fact)
	)`,
}

func init() { migrations = append(migrations, findMigrations...) }
