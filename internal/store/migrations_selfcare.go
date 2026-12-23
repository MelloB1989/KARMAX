package store

// The table of internal/selfcare: faults, the changes made to fix them, and
// which version of a recipe or config is in use. Additive, and empty until
// KARMAX_SELFCHECK is set. at is in Unix milliseconds.
var selfcareMigrations = []string{
	`CREATE TABLE IF NOT EXISTS selfcare_rows (
		kind TEXT NOT NULL,
		id   TEXT NOT NULL,
		at   INT8 NOT NULL DEFAULT 0,
		doc  TEXT NOT NULL,
		PRIMARY KEY (kind, id)
	)`,
}

func init() { migrations = append(migrations, selfcareMigrations...) }
