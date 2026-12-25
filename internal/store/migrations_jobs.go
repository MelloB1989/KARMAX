package store

// What is known of a job stored as a cron that names one date (see
// internal/scheduler/oneshot.go). A finished one-time job is disabled and
// marked, never deleted: an older KARMAX leaves a disabled job alone too.
var jobMigrations = []string{
	`ALTER TABLE scheduled_jobs ADD COLUMN mark TEXT NOT NULL DEFAULT ''`,
}

func init() { migrations = append(migrations, jobMigrations...) }
