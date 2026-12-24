package store

// Whose a stored task is (internal/circle). Additive, and empty until
// KARMAX_PEOPLE=on: a task runs with a shell, so with it on one runs only when
// this says that the operator's own work made it.
var circleMigrations = []string{
	`ALTER TABLE tasks ADD COLUMN circle TEXT NOT NULL DEFAULT ''`,
	`ALTER TABLE waiters ADD COLUMN circle TEXT NOT NULL DEFAULT ''`,
}

func init() { migrations = append(migrations, circleMigrations...) }
