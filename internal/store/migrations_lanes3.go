package store

// Who was acting when (internal/agent/laneagent.go, executeRecorded): one row
// per call of a tool that may act, with the turn that made it, or "nobody".
// What a tool puts in the record of messages carries no turn; the calls that
// ran when it was written say whose it can be. Additive, and empty until
// KARMAX_COALESCE is set.
var laneRunMigrations = []string{
	`CREATE TABLE IF NOT EXISTS turn_runs (
		id         TEXT PRIMARY KEY,
		batch_id   TEXT NOT NULL,
		started_at INT8 NOT NULL,
		ended_at   INT8 NOT NULL DEFAULT 0
	)`,
	`CREATE INDEX IF NOT EXISTS idx_turn_runs_ended ON turn_runs(ended_at)`,
}

func init() { migrations = append(migrations, laneRunMigrations...) }
