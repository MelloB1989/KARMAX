package store

// What lanes know beside their events (internal/agent/laneoutage.go,
// lanedid.go). Additive, and empty until KARMAX_COALESCE is set.
var laneStateMigrations = []string{
	// One row per thing remembered: an outage in progress, or what a failed
	// turn had done, for the next turn of its lane.
	`CREATE TABLE IF NOT EXISTS lane_state (
		agent_id   TEXT NOT NULL,
		name       TEXT NOT NULL,
		value      TEXT NOT NULL,
		updated_at INT8 NOT NULL,
		PRIMARY KEY (agent_id, name)
	)`,
}

func init() { migrations = append(migrations, laneStateMigrations...) }
