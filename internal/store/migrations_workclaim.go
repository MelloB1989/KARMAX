package store

// What the owner of a piece of work is still to be told (internal/workclaim).
var workclaimMigrations = []string{
	`CREATE TABLE IF NOT EXISTS work_deliveries (
		id         TEXT PRIMARY KEY,
		item_id    TEXT NOT NULL,
		event_id   TEXT NOT NULL DEFAULT '',
		to_kind    TEXT NOT NULL DEFAULT '',
		to_session TEXT NOT NULL DEFAULT '',
		state      TEXT NOT NULL,
		tries      INT8 NOT NULL DEFAULT 0,
		made       INT8 NOT NULL,
		due        INT8 NOT NULL,
		doc        TEXT NOT NULL
	)`,
	`CREATE INDEX IF NOT EXISTS idx_work_deliveries_due ON work_deliveries(state, due)`,
}

func init() { migrations = append(migrations, workclaimMigrations...) }
