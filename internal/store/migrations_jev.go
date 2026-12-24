package store

// What the paid calls to the decision model came to: one row for each day (UTC)
// and use, counts only. Written by internal/jevgate.
var jevMigrations = []string{
	`CREATE TABLE IF NOT EXISTS jev_spend (
		day    TEXT NOT NULL,
		used   TEXT NOT NULL,
		calls  INT8 NOT NULL DEFAULT 0,
		failed INT8 NOT NULL DEFAULT 0,
		tokens INT8 NOT NULL DEFAULT 0,
		PRIMARY KEY (day, used)
	)`,
}

func init() { migrations = append(migrations, jevMigrations...) }
