package store

// The tables of memory writes: what is on its way to GitLoom, where each fact
// came from, and what a fact said before it was replaced. All additive;
// memory_outbox stays empty until KARMAX_MEMORY_OUTBOX is set.
//
// Times are Unix milliseconds. INT8 is 64 bits on all three databases.
var outboxMigrations = []string{
	// One row is one change to one fact of a document, never the document:
	// was is the fact it replaces or removes, entry the fact it writes.
	`CREATE TABLE IF NOT EXISTS memory_outbox (
		id         TEXT PRIMARY KEY,
		namespace  TEXT NOT NULL,
		agent_id   TEXT NOT NULL,
		path       TEXT NOT NULL,
		kind       TEXT NOT NULL,
		seq        INT8 NOT NULL,
		priority   INTEGER NOT NULL DEFAULT 0,
		entry      TEXT NOT NULL,
		was        TEXT NOT NULL,
		status     TEXT NOT NULL,
		attempts   INTEGER NOT NULL DEFAULT 0,
		alone      INTEGER NOT NULL DEFAULT 0,
		next_at    INT8 NOT NULL DEFAULT 0,
		failing    INT8 NOT NULL DEFAULT 0,
		created_at INT8 NOT NULL,
		done_at    INT8 NOT NULL DEFAULT 0,
		reason     TEXT NOT NULL
	)`,
	`CREATE INDEX IF NOT EXISTS idx_memory_outbox_due ON memory_outbox(status, next_at)`,
	`CREATE INDEX IF NOT EXISTS idx_memory_outbox_ns ON memory_outbox(namespace, status)`,

	// Where a fact came from. doc is a hash of namespace and path, and fact a
	// hash of the text: one document holds facts from many places. A row goes
	// when its fact does.
	`CREATE TABLE IF NOT EXISTS memory_sources (
		id        TEXT PRIMARY KEY,
		namespace TEXT NOT NULL,
		doc       TEXT NOT NULL,
		fact      TEXT NOT NULL,
		audience  TEXT NOT NULL,
		boundary  TEXT NOT NULL DEFAULT '',
		source    TEXT NOT NULL,
		at        INT8 NOT NULL
	)`,
	`CREATE INDEX IF NOT EXISTS idx_memory_sources_doc ON memory_sources(doc)`,

	`CREATE TABLE IF NOT EXISTS memory_history (
		id     TEXT PRIMARY KEY,
		doc    TEXT NOT NULL,
		was    TEXT NOT NULL,
		became TEXT NOT NULL,
		why    TEXT NOT NULL,
		source TEXT NOT NULL,
		at     INT8 NOT NULL
	)`,
	`CREATE INDEX IF NOT EXISTS idx_memory_history_doc ON memory_history(doc, at)`,
}

func init() { migrations = append(migrations, outboxMigrations...) }
