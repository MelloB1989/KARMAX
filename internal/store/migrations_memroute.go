package store

// What internal/memroute decided about each fact: who it is for, by which
// layer, on what probabilities. It holds ids, hashes and numbers, never the
// fact's text. was is where the code without routing put it, so that shadow
// mode can be compared. at is Unix milliseconds. Additive, and empty until
// KARMAX_MEMORY_ROUTING is set.
var memrouteMigrations = []string{
	`CREATE TABLE IF NOT EXISTS memory_routes (
		id        TEXT PRIMARY KEY,
		at        INT8 NOT NULL,
		mode      TEXT NOT NULL,
		namespace TEXT NOT NULL,
		handle    TEXT NOT NULL,
		fact      TEXT NOT NULL,
		audience  TEXT NOT NULL,
		layer     TEXT NOT NULL,
		was       TEXT NOT NULL,
		source    TEXT NOT NULL,
		decision  TEXT NOT NULL
	)`,
	`CREATE INDEX IF NOT EXISTS idx_memory_routes_at ON memory_routes(at)`,
	`CREATE INDEX IF NOT EXISTS idx_memory_routes_handle ON memory_routes(handle)`,
}

func init() { migrations = append(migrations, memrouteMigrations...) }
