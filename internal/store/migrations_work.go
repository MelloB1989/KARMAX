package store

// The tables of internal/work: live work, decided here and copied to GitLoom
// from state_outbox. All additive, and empty until KARMAX_WORK is set.
//
// Times are Unix seconds except in state_outbox, which speaks GitLoom's
// milliseconds. doc columns hold the row as JSON, as it is copied; the other
// columns are what it is looked up by.
//
// INT8 is 64 bits on all three databases. INTEGER is 32 on MySQL and Postgres,
// where a time in milliseconds does not fit.
var workMigrations = []string{
	`CREATE TABLE IF NOT EXISTS work_items (
		id            TEXT PRIMARY KEY,
		boundary      TEXT NOT NULL,
		kind          TEXT NOT NULL,
		status        TEXT NOT NULL,
		owner_kind    TEXT NOT NULL DEFAULT '',
		epoch         INT8 NOT NULL DEFAULT 0,
		rev           INT8 NOT NULL,
		last_event_at INT8 NOT NULL DEFAULT 0,
		updated_at    INT8 NOT NULL,
		purge_after   INT8 NOT NULL DEFAULT 0,
		doc           TEXT NOT NULL
	)`,
	`CREATE INDEX IF NOT EXISTS idx_work_items_live ON work_items(status, last_event_at)`,
	`CREATE INDEX IF NOT EXISTS idx_work_items_boundary ON work_items(boundary, status)`,

	// One ref names one item within a boundary. ref_hash keys it because a
	// key can be longer than an index allows.
	`CREATE TABLE IF NOT EXISTS work_refs (
		boundary TEXT NOT NULL,
		kind     TEXT NOT NULL,
		ref_hash TEXT NOT NULL,
		ref      TEXT NOT NULL,
		item_id  TEXT NOT NULL,
		how      TEXT NOT NULL,
		event_id TEXT NOT NULL DEFAULT '',
		rev      INT8 NOT NULL,
		PRIMARY KEY (boundary, kind, ref_hash)
	)`,
	`CREATE INDEX IF NOT EXISTS idx_work_refs_item ON work_refs(item_id)`,

	`CREATE TABLE IF NOT EXISTS work_notes (
		id         TEXT PRIMARY KEY,
		boundary   TEXT NOT NULL,
		audience   TEXT NOT NULL,
		item_id    TEXT NOT NULL DEFAULT '',
		event_id   TEXT NOT NULL DEFAULT '',
		rev        INT8 NOT NULL,
		created_at INT8 NOT NULL,
		expires_at INT8 NOT NULL,
		doc        TEXT NOT NULL
	)`,
	`CREATE INDEX IF NOT EXISTS idx_work_notes_boundary ON work_notes(boundary, expires_at)`,
	`CREATE INDEX IF NOT EXISTS idx_work_notes_item ON work_notes(item_id)`,

	// via_kind and via_hash are the ref that matched the event, so a split can
	// follow what came through it. Labels only: never a message's text.
	`CREATE TABLE IF NOT EXISTS work_events (
		event_id TEXT PRIMARY KEY,
		item_id  TEXT NOT NULL,
		boundary TEXT NOT NULL,
		chat     TEXT NOT NULL DEFAULT '',
		audience TEXT NOT NULL,
		at       INT8 NOT NULL,
		placed   INT8 NOT NULL,
		what     TEXT NOT NULL,
		title    TEXT NOT NULL,
		severity TEXT NOT NULL DEFAULT '',
		outcome  TEXT NOT NULL DEFAULT '',
		how      TEXT NOT NULL,
		via_kind TEXT NOT NULL DEFAULT '',
		via_hash TEXT NOT NULL DEFAULT '',
		via_ref  TEXT NOT NULL,
		p        REAL NOT NULL DEFAULT 0,
		delivery TEXT NOT NULL DEFAULT 'pending'
	)`,
	`CREATE INDEX IF NOT EXISTS idx_work_events_item ON work_events(item_id, at)`,

	`CREATE TABLE IF NOT EXISTS work_sessions (
		id       TEXT PRIMARY KEY,
		boundary TEXT NOT NULL,
		rev      INT8 NOT NULL,
		seen_at  INT8 NOT NULL,
		doc      TEXT NOT NULL
	)`,

	// A row with no boundary is a ref that has put events in an island and
	// waits for a person to map it.
	`CREATE TABLE IF NOT EXISTS work_map (
		ref_hash TEXT PRIMARY KEY,
		ref      TEXT NOT NULL,
		boundary TEXT NOT NULL DEFAULT '',
		island   TEXT NOT NULL,
		rev      INT8 NOT NULL,
		seen_at  INT8 NOT NULL
	)`,

	`CREATE TABLE IF NOT EXISTS work_receipts (
		id      TEXT PRIMARY KEY,
		session TEXT NOT NULL,
		item_id TEXT NOT NULL DEFAULT '',
		hash    TEXT NOT NULL,
		state   TEXT NOT NULL,
		at      INT8 NOT NULL
	)`,
	`CREATE INDEX IF NOT EXISTS idx_work_receipts_session ON work_receipts(session, at)`,

	// The shadow log: ids and probabilities only.
	`CREATE TABLE IF NOT EXISTS work_routes (
		id       TEXT PRIMARY KEY,
		event_id TEXT NOT NULL,
		boundary TEXT NOT NULL,
		chosen   TEXT NOT NULL DEFAULT '',
		p        REAL NOT NULL DEFAULT 0,
		how      TEXT NOT NULL,
		model    TEXT NOT NULL DEFAULT '',
		at       INT8 NOT NULL,
		verdict  TEXT NOT NULL DEFAULT ''
	)`,
	`CREATE INDEX IF NOT EXISTS idx_work_routes_at ON work_routes(at)`,

	// One row per state key, holding its newest revision. A sent row stays:
	// version is what the next write must name, and the row is what a
	// comparison with GitLoom reads.
	`CREATE TABLE IF NOT EXISTS state_outbox (
		skey        TEXT PRIMARY KEY,
		boundary    TEXT NOT NULL,
		rev         INT8 NOT NULL,
		value       TEXT NOT NULL,
		write_id    TEXT NOT NULL,
		written_at  INT8 NOT NULL,
		expires_at  INT8 NOT NULL DEFAULT 0,
		purge_after INT8 NOT NULL DEFAULT 0,
		version     INT8 NOT NULL DEFAULT 0,
		status      TEXT NOT NULL,
		attempts    INTEGER NOT NULL DEFAULT 0,
		next_at     INT8 NOT NULL DEFAULT 0,
		failing     INT8 NOT NULL DEFAULT 0,
		reason      TEXT NOT NULL
	)`,
	`CREATE INDEX IF NOT EXISTS idx_state_outbox_due ON state_outbox(status, next_at)`,
}

func init() { migrations = append(migrations, workMigrations...) }
