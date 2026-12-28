package store

// Where the words of a task are from (internal/memory). Additive: a version
// without it writes tasks that have none, and those may be from anywhere.
var taskSourceMigrations = []string{
	`ALTER TABLE tasks ADD COLUMN source TEXT NOT NULL DEFAULT ''`,
}

func init() { migrations = append(migrations, taskSourceMigrations...) }
