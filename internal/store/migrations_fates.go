package store

// The tables of message fates: what became of a message after it was said
// (edited, deleted), and what memory has still to be told of it. Additive;
// both stay empty until KARMAX_COMMS_REVISIONS is set.
//
// Times are Unix nanoseconds. INT8 is 64 bits on all three databases.
var fateMigrations = []string{
	// One row per message on one account: the truth of its fate. Saving the
	// message and applying an edit or deletion read and write it in one
	// transaction, by compare-and-set on rev.
	`CREATE TABLE IF NOT EXISTS message_fates (
		service    TEXT NOT NULL,
		account    TEXT NOT NULL,
		chat       TEXT NOT NULL,
		message_id TEXT NOT NULL,
		row_id     TEXT NOT NULL,
		rev        INT8 NOT NULL DEFAULT 0,
		deleted    INTEGER NOT NULL DEFAULT 0,
		hide       INTEGER NOT NULL DEFAULT 0,
		edit_at    INT8 NOT NULL DEFAULT 0,
		held       TEXT NOT NULL DEFAULT '',
		first_at   INT8 NOT NULL DEFAULT 0,
		next_at    INT8 NOT NULL DEFAULT 0,
		tries      INTEGER NOT NULL DEFAULT 0,
		updated_at INT8 NOT NULL DEFAULT 0,
		PRIMARY KEY (service, account, chat, message_id)
	)`,
	`CREATE INDEX IF NOT EXISTS idx_message_fates_row ON message_fates(chat, row_id)`,
	`CREATE INDEX IF NOT EXISTS idx_message_fates_due ON message_fates(next_at)`,
	// What memory is still to be told, written in the transaction that
	// changed the fate; a row goes once memory took it.
	`CREATE TABLE IF NOT EXISTS revision_outbox (
		id         TEXT PRIMARY KEY,
		service    TEXT NOT NULL,
		account    TEXT NOT NULL,
		chat       TEXT NOT NULL,
		message_id TEXT NOT NULL,
		seq        INT8 NOT NULL,
		body       TEXT NOT NULL,
		tries      INTEGER NOT NULL DEFAULT 0,
		next_at    INT8 NOT NULL DEFAULT 0,
		created_at INT8 NOT NULL,
		given_up   INTEGER NOT NULL DEFAULT 0
	)`,
	`CREATE INDEX IF NOT EXISTS idx_revision_outbox_due ON revision_outbox(next_at, seq)`,
	`CREATE INDEX IF NOT EXISTS idx_revision_outbox_msg ON revision_outbox(service, account, chat, message_id)`,
}

func init() { migrations = append(migrations, fateMigrations...) }
